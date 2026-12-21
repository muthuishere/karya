// Command karya-connect connects a provider: it reads the key with no echo,
// stores it in the sec vault, records only the reference (sec:NAME) in
// ~/.karya/karya.json, and checks it with a live models call. The terminal's
// /connect runs it; a key never crosses the wire.
//
//	karya-connect <provider>              prompt for a key, store as sec:KARYA_<PROVIDER>_KEY
//	karya-connect <provider> --sec NAME   prompt, store under NAME
//	karya-connect <provider> --env NAME   no prompt: the key lives in $NAME
//	karya-connect                         list providers and their state
//
// Add a custom provider or model (written to ~/.config/karya/providers.yaml):
//
//	karya-connect mybox --url https://llm.example.com/v1 [--style openai|anthropic] \
//	    [--header 'X-Org=acme' --header 'Authorization=Bearer ${MYBOX_TOKEN}'] \
//	    [--model qwen3-32b --model big:200000] [--dotenv MYBOX_KEY | --env NAME | --sec NAME | --no-key]
//	karya-connect mybox --model another-model      add a model to an existing provider
package connect

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
	"gopkg.in/yaml.v3"

	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/osfile"
	"github.com/muthuishere/karya/core/providers"
)

// Main adds or checks a provider key.
func Main(args []string) int {
	if err := run(args); err != nil {
		fmt.Fprintln(os.Stderr, "karya connect:", err)
		pause()
		return 1
	}
	pause()
	return 0
}

// pause keeps the result visible when run from the terminal's /connect.
func pause() {
	if os.Getenv("KARYA_CONNECT_PAUSE") == "1" {
		fmt.Fprint(os.Stderr, "\npress enter to return ")
		bufio.NewReader(os.Stdin).ReadString('\n')
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("karya-connect", flag.ContinueOnError)
	secName := fs.String("sec", "", "sec vault name to store the key under")
	envName := fs.String("env", "", "use the environment variable NAME instead of storing a key")
	urlFlag := fs.String("url", "", "base URL (up to /v1) of a custom provider to add")
	style := fs.String("style", "", "wire style of a custom provider: openai (default) or anthropic")
	dotenv := fs.String("dotenv", "", "use NAME from ~/.config/karya/.env instead of storing a key")
	noKey := fs.Bool("no-key", false, "a custom provider that needs no key (local server)")
	var headers, models multi
	fs.Var(&headers, "header", "extra header NAME=VALUE (value may be env:X, sec:X, dotenv:X or have ${NAME}); repeatable")
	fs.Var(&models, "model", "model id to add, optionally id:contextTokens; repeatable")
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if id == "" && fs.NArg() > 0 { // the flags came first: karya connect --url U myid
		id = fs.Arg(0)
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return err
		}
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q (usage: karya connect [id] [flags])", fs.Args())
	}
	if id == "" && fs.NFlag() > 0 {
		return fmt.Errorf("flags need a provider id: karya connect <id> --url https://host/v1 --model NAME")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	reg, err := providers.Load(home, wd)
	if err != nil {
		return err
	}
	reg.HasSecret = keys.Has
	keys.SetAliases(reg.Secrets)
	if id == "" {
		for _, pid := range reg.IDs() {
			ok, why := reg.Ready(reg.P[pid])
			mark := "✓"
			if !ok {
				mark = "✗ " + why
			}
			fmt.Printf("%-12s %-5s %s\n", pid, reg.P[pid].Kind, mark)
		}
		return nil
	}
	p := reg.P[id]
	editing := *urlFlag != "" || len(headers) > 0 || len(models) > 0 || *style != "" || *noKey
	if p == nil && *urlFlag == "" {
		return fmt.Errorf("unknown provider %q: add it with --url (karya-connect %s --url https://host/v1 --model NAME), or have: %s", id, id, strings.Join(reg.IDs(), ", "))
	}
	yamlPath := providers.YAMLPath(home)
	if editing {
		if err := editYAML(yamlPath, id, func(e map[string]any) error {
			if *urlFlag != "" {
				e["baseURL"] = strings.TrimRight(*urlFlag, "/")
			}
			if *style != "" {
				e["style"] = *style
			}
			if *noKey {
				e["noKey"] = true
			}
			if len(headers) > 0 {
				h, _ := e["headers"].(map[string]any)
				if h == nil {
					h = map[string]any{}
				}
				for _, kv := range headers {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || strings.TrimSpace(k) == "" {
						return fmt.Errorf("--header %q: want NAME=VALUE", kv)
					}
					h[strings.TrimSpace(k)] = v
				}
				e["headers"] = h
			}
			if len(models) > 0 {
				m, _ := e["models"].(map[string]any)
				if m == nil {
					m = map[string]any{}
				}
				for _, spec := range models {
					mid, ctx := spec, 0
					if i := strings.LastIndex(spec, ":"); i > 0 {
						if n, err := strconv.Atoi(spec[i+1:]); err == nil {
							mid, ctx = spec[:i], n
						}
					}
					entry := map[string]any{}
					if ctx > 0 {
						entry["context"] = ctx
					}
					m[mid] = entry
				}
				e["models"] = m
			}
			return nil
		}); err != nil {
			return err
		}
		fmt.Printf("%s: saved to %s\n", id, yamlPath)
		if reg, err = providers.Load(home, wd); err != nil {
			return err
		}
		reg.HasSecret = keys.Has
		keys.SetAliases(reg.Secrets)
		p = reg.P[id]
		if *envName == "" && *secName == "" && *dotenv == "" && (len(models) > 0 && *urlFlag == "" || p.NoKey || p.Key != "") {
			// models only, or nothing to ask: just check it.
			return check(reg, p, home)
		}
	}
	if p.Kind == providers.KindACP {
		argv, err := reg.Argv(p)
		if err != nil {
			return fmt.Errorf("%w; install the agent's ACP adapter, or set provider.%s.command in %s", err, id, providers.GlobalPath(home))
		}
		fmt.Printf("%s is ready: %s (an ACP agent signs in with its own login; no key needed here)\n", id, strings.Join(argv, " "))
		if id == "claude" {
			fmt.Println("note: Claude Code runs on your own login: your Claude subscription (claude login) or ANTHROPIC_API_KEY if set.\n" +
				"      Karya never sees or bills it. Anthropic's terms decide what a subscription may be used for; check them.")
		}
		return nil
	}
	if p.NoKey {
		fmt.Printf("%s is a local server (%s): no key needed\n", id, p.BaseURL)
		return check(reg, p, home)
	}

	var ref string
	switch {
	case *dotenv != "":
		ref = "dotenv:" + *dotenv
	case *envName != "":
		ref = "env:" + *envName
		if os.Getenv(*envName) == "" {
			fmt.Printf("note: $%s is not set in this shell\n", *envName)
		}
	default:
		name := *secName
		if name == "" {
			name = "KARYA_" + strings.ToUpper(strings.ReplaceAll(id, "-", "_")) + "_KEY"
		}
		fmt.Printf("%s API key (stored in the sec vault as %s; not shown): ", p.Name, name)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			return fmt.Errorf("read key: %w", err)
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return errors.New("empty key; nothing changed")
		}
		if err := keys.Store(name, v); err != nil {
			return err
		}
		ref = "sec:" + name
	}
	dest := providers.GlobalPath(home)
	if editing || fileDefines(yamlPath, id) {
		dest = yamlPath
		err = editYAML(yamlPath, id, func(e map[string]any) error { e["key"] = ref; return nil })
	} else {
		err = setKeyRef(dest, id, ref)
	}
	if err != nil {
		return err
	}
	p.Key = ref
	fmt.Printf("%s: key %s recorded in %s\n", id, ref, dest)
	return check(reg, p, home)
}

// check lists models live: proves the key and the URL work.
func check(reg *providers.Registry, p *providers.Provider, home string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	key := func(ref string) (string, error) {
		k, err := keys.Resolve(ref)
		if err != nil {
			return "", err
		}
		if k.Value != "" {
			return k.Value, nil
		}
		return os.Getenv(k.Env), nil
	}
	ms, err := reg.Models(ctx, p, key, filepath.Join(home, ".karya", "cache"), true)
	if err != nil {
		return fmt.Errorf("check failed: %w", err)
	}
	fmt.Printf("ok: %d models. Use /model %s/<id>  (/models %s lists them)\n", len(ms), p.ID, p.ID)
	return nil
}

// setKeyRef writes provider.<id>.key = ref, keeping everything else in the file.
func setKeyRef(path, id, ref string) error {
	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	prov, _ := doc["provider"].(map[string]any)
	if prov == nil {
		prov = map[string]any{}
		doc["provider"] = prov
	}
	entry, _ := prov[id].(map[string]any)
	if entry == nil {
		entry = map[string]any{}
		prov[id] = entry
	}
	entry["key"] = ref
	if _, ok := doc["model"]; !ok {
		doc["model"] = id // first provider connected becomes the default
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return osfile.Rename(tmp, path)
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// readYAMLDoc reads providers.yaml as a map ({} when absent).
func readYAMLDoc(path string) (map[string]any, error) {
	doc := map[string]any{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

// providersNode finds (or makes) the provider map: under "providers:" /
// "provider:" when the file uses one, else the top level.
func providersNode(doc map[string]any) map[string]any {
	for _, k := range []string{"providers", "provider"} {
		if m, ok := doc[k].(map[string]any); ok {
			return m
		}
	}
	m := map[string]any{}
	doc["providers"] = m
	return m
}

func fileDefines(path, id string) bool {
	doc, err := readYAMLDoc(path)
	if err != nil {
		return false
	}
	_, ok := providersNode(doc)[id]
	return ok
}

// editYAML changes provider id's entry in providers.yaml (0600; comments in
// the file are not kept).
func editYAML(path, id string, fn func(map[string]any) error) error {
	doc, err := readYAMLDoc(path)
	if err != nil {
		return err
	}
	prov := providersNode(doc)
	e, _ := prov[id].(map[string]any)
	if e == nil {
		e = map[string]any{}
		prov[id] = e
	}
	if err := fn(e); err != nil {
		return err
	}
	b, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return osfile.Rename(tmp, path)
}
