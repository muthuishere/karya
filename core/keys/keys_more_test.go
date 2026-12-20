package keys

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolate points every lookup at an empty temp home with no vault.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("KARYA_NO_SEC", "1")
	t.Setenv("KARYA_CROSSMEM", "off")
	t.Setenv("KARYA_WEB", "off")
	SetAliases(nil)
	t.Cleanup(func() { SetAliases(nil) })
	return home
}

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

const fakeKey = "fake-local-key-0123456789abcdef"

func TestParseDotenvEdgeCases(t *testing.T) {
	in := strings.Join([]string{
		"# a comment",
		"",
		"PLAIN=plain-value",
		"export EXPORTED=exp-value",
		"  SPACED  =  spaced-value  ",
		`DQ="double quoted"`,
		`SQ='single quoted'`,
		`HASHQ="has # inside"`,
		"COMMENTED=value # trailing comment",
		"NOSPACEHASH=value#kept",
		"EQ=a=b=c",
		"EMPTY=",
		"CRLF=crlf-value\r",
		"NOEQUALS",
		`ONEQUOTE="`,
		`QCOMMENT="quoted-value" # a note`,
		`SQCOMMENT='sq-value'   # a note`,
	}, "\n")
	got := ParseDotenv(in)
	want := map[string]string{
		"PLAIN":       "plain-value",
		"EXPORTED":    "exp-value",
		"SPACED":      "spaced-value",
		"DQ":          "double quoted",
		"SQ":          "single quoted",
		"HASHQ":       "has # inside",
		"COMMENTED":   "value",
		"NOSPACEHASH": "value#kept",
		"EQ":          "a=b=c",
		"EMPTY":       "",
		"CRLF":        "crlf-value",
		"ONEQUOTE":    `"`,
		"QCOMMENT":    "quoted-value",
		"SQCOMMENT":   "sq-value",
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s = %q (present %v), want %q", k, g, ok, v)
		}
	}
	if _, ok := got["NOEQUALS"]; ok {
		t.Error("a line without = was parsed")
	}
	if len(got) != len(want) {
		t.Errorf("parsed %d keys, want %d: %v", len(got), len(want), got)
	}
}

func TestDotenvFilesOrderAndXDG(t *testing.T) {
	home := isolate(t)
	fs := DotenvFiles()
	if len(fs) != 2 || fs[0] != filepath.Join(home, ".config", "karya", ".env") || fs[1] != filepath.Join(home, ".karya", ".env") {
		t.Fatalf("files = %v", fs)
	}
	x := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", x)
	if fs := DotenvFiles(); fs[0] != filepath.Join(x, "karya", ".env") {
		t.Fatalf("XDG not honoured: %v", fs)
	}
}

func TestResolveRefs(t *testing.T) {
	home := isolate(t)
	writeFile(t, filepath.Join(home, ".config", "karya", ".env"), "FIRST_KEY="+fakeKey+"-cfg\nSHARED=from-config\n")
	writeFile(t, filepath.Join(home, ".karya", ".env"), "SECOND_KEY="+fakeKey+"-karya\nSHARED=from-karya\n")
	custom := filepath.Join(home, "proj", "my.env")
	writeFile(t, custom, "CUSTOM_KEY='"+fakeKey+"-custom'\n")
	t.Setenv("IN_ENV", fakeKey+"-env")
	t.Setenv("FIRST_KEY", "") // empty env falls through to dotenv

	for _, c := range []struct {
		ref, env, value string
		wantErr         bool
	}{
		{ref: "env:IN_ENV", env: "IN_ENV"},
		{ref: "IN_ENV", env: "IN_ENV"},
		{ref: "  env:IN_ENV  ", env: "IN_ENV"},
		{ref: "${IN_ENV}", env: "IN_ENV"},
		{ref: "${env:IN_ENV}", env: "IN_ENV"},
		{ref: "env:NOT_SET_ANYWHERE", env: "NOT_SET_ANYWHERE"}, // the engine reports it missing
		{ref: "FIRST_KEY", value: fakeKey + "-cfg"},
		{ref: "env:SECOND_KEY", value: fakeKey + "-karya"},
		{ref: "SHARED", value: "from-config"}, // the config file comes first
		{ref: "dotenv:SECOND_KEY", value: fakeKey + "-karya"},
		{ref: "${dotenv:SECOND_KEY}", value: fakeKey + "-karya"},
		{ref: "dotenv:" + custom + "#CUSTOM_KEY", value: fakeKey + "-custom"},
		{ref: "dotenv:~/proj/my.env#CUSTOM_KEY", value: fakeKey + "-custom"},
		{ref: "dotenv:MISSING", wantErr: true},
		{ref: "dotenv:" + custom + "#FIRST_KEY", wantErr: true}, // a path limits the lookup to that file
		{ref: "dotenv:/no/such/file.env#X", wantErr: true},
		{ref: "env:", wantErr: true},
	} {
		k, err := Resolve(c.ref)
		if c.wantErr {
			if err == nil {
				t.Errorf("%q: want an error, got %+v", c.ref, k)
			} else if strings.Contains(err.Error(), fakeKey) {
				t.Errorf("%q: error leaks the value: %v", c.ref, err)
			}
			continue
		}
		if err != nil || k.Env != c.env || k.Value != c.value {
			t.Errorf("%q -> env %q value %q err %v; want env %q value %q", c.ref, k.Env, k.Value, err, c.env, c.value)
		}
		if k.Ref != c.ref && k.Ref != strings.TrimSpace(c.ref) {
			t.Errorf("%q: Ref = %q", c.ref, k.Ref)
		}
	}
}

// A name only in a .env file resolves from it: Has (which also looks at
// .env files) must not send it to the vault, where it is not.
func TestBareNameOnlyInDotenvWithVaultCheck(t *testing.T) {
	home := isolate(t)
	writeFile(t, filepath.Join(home, ".karya", ".env"), "ONLY_DOTENV="+fakeKey+"\n")
	if !Has("ONLY_DOTENV") {
		t.Fatal("Has should see the .env entry")
	}
	k, err := Resolve("ONLY_DOTENV")
	if err != nil || k.Value != fakeKey {
		t.Fatalf("bare name in .env: %+v %v", k, err)
	}
	if k, err := Resolve("env:ONLY_DOTENV"); err != nil || k.Value != fakeKey {
		t.Fatalf("env: name in .env: %+v %v", k, err)
	}
}

func TestAliasChains(t *testing.T) {
	home := isolate(t)
	writeFile(t, filepath.Join(home, ".karya", ".env"), "REAL_DOT="+fakeKey+"\n")
	t.Setenv("ALIASED_ENV", "")
	t.Setenv("TARGET_ENV", fakeKey+"-t")
	SetAliases(map[string]string{
		"VIA_DOTENV": "dotenv:REAL_DOT",
		"VIA_ENV":    "env:TARGET_ENV",
		"LOOP_A":     "env:LOOP_B",
		"LOOP_B":     "env:LOOP_A",
	})
	if k, err := Resolve("VIA_DOTENV"); err != nil || k.Value != fakeKey || k.Ref != "VIA_DOTENV" {
		t.Errorf("alias to dotenv: %+v %v", k, err)
	}
	if k, err := Resolve("${VIA_ENV}"); err != nil || k.Env != "TARGET_ENV" || k.Ref != "${VIA_ENV}" {
		t.Errorf("braced alias: %+v %v", k, err)
	}
	// An alias target is not re-aliased: a cycle ends after one hop.
	if k, err := Resolve("LOOP_A"); err != nil || k.Env != "LOOP_B" {
		t.Errorf("alias cycle: %+v %v", k, err)
	}
	// sec: and dotenv: refs are never aliased.
	SetAliases(map[string]string{"dotenv:REAL_DOT": "env:TARGET_ENV"})
	if k, err := Resolve("dotenv:REAL_DOT"); err != nil || k.Value != fakeKey {
		t.Errorf("dotenv ref aliased: %+v %v", k, err)
	}
	SetAliases(map[string]string{"HAS_DOT": "dotenv:REAL_DOT", "HAS_MISSING": "dotenv:NOPE", "HAS_ENV": "env:TARGET_ENV", "HAS_CMD": "${echo x}"})
	for name, want := range map[string]bool{"HAS_DOT": true, "HAS_MISSING": false, "HAS_ENV": true, "HAS_CMD": true, "UNKNOWN_NAME": false} {
		if got := Has(name); got != want {
			t.Errorf("Has(%s) = %v, want %v", name, got, want)
		}
	}
}

func TestCommandRefErrorsDoNotLeakStderr(t *testing.T) {
	isolate(t)
	_, err := Resolve("${echo " + fakeKey + " 1>&2; exit 3}")
	if err == nil {
		t.Fatal("failing command must error")
	}
	// The command text itself is shown (it is the user's reference); its
	// stderr output is not.
	if strings.Count(err.Error(), fakeKey) > 1 {
		t.Errorf("stderr leaked: %v", err)
	}
	if _, err := Resolve("${printf ''}"); err == nil || !strings.Contains(err.Error(), "printed nothing") {
		t.Errorf("empty output: %v", err)
	}
	if k, err := Resolve("${printf '  " + fakeKey + "\\n\\n'}"); err != nil || k.Value != fakeKey {
		t.Errorf("output is trimmed: %+v %v", k, err)
	}
}

func TestIsCommandRef(t *testing.T) {
	for ref, want := range map[string]bool{
		"${op read op://x/y}": true,
		"${sec:NAME}":         false,
		"${NAME}":             false,
		"  ${a\tb}  ":         true,
		"${a b":               false,
		"env:X":               false,
		"Bearer ${a b}":       false, // only a whole ${...} is a command ref
	} {
		if got := IsCommandRef(ref); got != want {
			t.Errorf("IsCommandRef(%q) = %v", ref, got)
		}
	}
}

// Redact hides the value in every encoding the vault redactor claims.
func TestRedactEncodings(t *testing.T) {
	sec := map[string]string{"PROVIDER_KEY": fakeKey}
	raw := []byte(fakeKey)
	jsonEsc := `fake-\"quoted\"-key-0123456789`
	for name, s := range map[string]string{
		"raw":            fakeKey,
		"base64":         base64.StdEncoding.EncodeToString(raw),
		"base64 raw":     base64.RawStdEncoding.EncodeToString(raw),
		"base64 url":     base64.URLEncoding.EncodeToString(raw),
		"base64 newline": base64.StdEncoding.EncodeToString(append(append([]byte{}, raw...), '\n')),
		"hex":            hex.EncodeToString(raw),
		"url":            url.QueryEscape(fakeKey + "/+="),
		"wrapped hex":    hex.EncodeToString(raw)[:20] + "\n" + hex.EncodeToString(raw)[20:],
		"wrapped crlf":   fakeKey[:10] + "\r\n" + fakeKey[10:],
	} {
		secs := sec
		if name == "url" {
			secs = map[string]string{"PROVIDER_KEY": fakeKey + "/+="}
		}
		out := string(Redact([]byte("before "+s+" after"), secs))
		if strings.Contains(out, s) || !strings.Contains(out, "[REDACTED:PROVIDER_KEY]") || !strings.HasPrefix(out, "before ") || !strings.HasSuffix(out, " after") {
			t.Errorf("%s: %q", name, out)
		}
	}
	// A JSON-escaped value (quotes as \") is caught.
	q := `fake-"quoted"-key-0123456789`
	if out := string(Redact([]byte(`{"v":"`+jsonEsc+`"}`), map[string]string{"K": q})); strings.Contains(out, jsonEsc) {
		t.Errorf("json-escaped: %q", out)
	}
	// Each line of a multi-line value (a PEM, say) is caught on its own.
	pem := "line-one-of-a-secret\nline-two-of-a-secret"
	if out := string(Redact([]byte("x line-two-of-a-secret y"), map[string]string{"PEM": pem})); strings.Contains(out, "line-two-of-a-secret") {
		t.Errorf("multi-line: %q", out)
	}
}

func TestRedactEdgeCases(t *testing.T) {
	in := []byte("nothing secret " + fakeKey)
	if out := Redact(in, nil); string(out) != string(in) {
		t.Error("nil map changed the output")
	}
	if out := Redact(in, map[string]string{}); string(out) != string(in) {
		t.Error("empty map changed the output")
	}
	if out := Redact(in, map[string]string{"EMPTY": ""}); string(out) != string(in) {
		t.Errorf("an empty value matched: %q", out)
	}
	// Overlapping secrets: the longer one wins, the shorter one is still hidden elsewhere.
	short := "fake-local-key"
	out := string(Redact([]byte(fakeKey+" and "+short), map[string]string{"LONG": fakeKey, "SHORT": short}))
	if out != "[REDACTED:LONG] and [REDACTED:SHORT]" {
		t.Errorf("overlap: %q", out)
	}
	// Two names with one value: a stable label (sorted name order).
	for i := 0; i < 5; i++ {
		if out := string(Redact([]byte(fakeKey), map[string]string{"B_NAME": fakeKey, "A_NAME": fakeKey})); out != "[REDACTED:A_NAME]" {
			t.Fatalf("label not stable: %q", out)
		}
	}
	// Large output around the value: the held-back tail is flushed.
	big := strings.Repeat("x", 100000) + fakeKey + strings.Repeat("y", 100000)
	out = string(Redact([]byte(big), map[string]string{"K": fakeKey}))
	if strings.Contains(out, fakeKey) || len(out) != 200000+len("[REDACTED:K]") {
		t.Errorf("big output: len %d", len(out))
	}
	// A short base64/hex-only output is redacted by Redact itself.
	b64 := base64.StdEncoding.EncodeToString([]byte(fakeKey))
	if out := string(Redact([]byte(b64), map[string]string{"K": fakeKey})); out != "[REDACTED:K]" {
		t.Errorf("short base64 output: %q", out)
	}
}
