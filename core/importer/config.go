package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/muthuishere/karya/core/providers"
)

// planConfig plans the machine config's default model when no config names
// one: the first provider that is ready on this machine.
func planConfig(env Env, r *Report) {
	reg, err := providers.Load(env.Home, env.Root)
	if err != nil {
		return // found says that the config cannot be read
	}
	path := providers.GlobalPath(env.Home)
	if reg.Model != "" {
		r.Found = append(r.Found, Found{"default model", reg.Model})
		return
	}
	if env.AutoModel == nil {
		return
	}
	if m := env.AutoModel(reg); m != "" {
		r.Config, r.Model = path, m
	} else {
		r.Found = append(r.Found, Found{"default model", "none: no agent CLI, key or local model is ready. Run karya connect"})
	}
}

// writeConfig adds "model" to the machine config and keeps the rest. A file
// with comments is left alone: rewriting it would lose them.
func writeConfig(r *Report) error {
	if r.Model == "" {
		return nil
	}
	cfg := map[string]json.RawMessage{}
	b, err := os.ReadFile(r.Config)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil && json.Unmarshal(b, &cfg) != nil {
		return fmt.Errorf("%s is not plain JSON, so it was left as it is; add this line to it yourself: \"model\": %q", r.Config, r.Model)
	}
	cfg["model"], _ = json.Marshal(r.Model)
	if err := os.MkdirAll(filepath.Dir(r.Config), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(r.Config), ".karya-json-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(jsonBytes(cfg))
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), r.Config)
}
