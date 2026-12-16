package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/mburakdonmez/knoll/internal/configfile"
)

// entry is the value of an MCP server entry, in the order Knoll writes it.
type entry = ordered

// format reads and edits one config file format. get, set and remove act on
// the member name of the object at keys; set and remove keep every other byte
// of the file where the format allows it.
type format interface {
	decode(src []byte) (any, error)
	get(src []byte, keys []string, name string) (any, bool, error)
	set(src []byte, keys []string, name string, e entry) ([]byte, error)
	remove(src []byte, keys []string, name string) ([]byte, error)
}

// Formats of MCP config files.
const (
	FormatJSON  = "json"
	FormatJSONC = "jsonc"
	FormatTOML  = "toml"
	FormatYAML  = "yaml"
)

func formatOf(name string) format {
	switch name {
	case FormatTOML:
		return tomlFormat{}
	case FormatYAML:
		return yamlFormat{}
	}
	return jsonFormat{}
}

// lookup walks the maps of doc along path.
func lookup(doc any, path []string) (any, bool) {
	cur := doc
	for _, k := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[k]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// normalize makes a decoded value comparable across formats: the JSON
// round trip turns every number into float64 and every map into map[string]any.
func normalize(v any) (any, error) {
	b, err := json.Marshal(jsonable(v))
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(b, &out)
	return out, err
}

// jsonable turns YAML maps with non-string keys into map[string]any.
func jsonable(v any) any {
	switch v := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(v))
		for k, e := range v {
			m[k] = jsonable(e)
		}
		return m
	case map[any]any:
		m := make(map[string]any, len(v))
		for k, e := range v {
			m[fmt.Sprint(k)] = jsonable(e)
		}
		return m
	case []any:
		a := make([]any, len(v))
		for i, e := range v {
			a[i] = jsonable(e)
		}
		return a
	}
	return v
}

// without removes path+name from a normalized document, then every map on
// the path that became empty, so a document before and after an edit
// compare equal outside the entry.
func without(doc any, keys []string, name string) any {
	m, ok := doc.(map[string]any)
	if !ok {
		return doc
	}
	out := maps.Clone(m)
	if len(keys) == 0 {
		delete(out, name)
		return out
	}
	child, ok := out[keys[0]]
	if !ok {
		return out
	}
	c := without(child, keys[1:], name)
	if cm, ok := c.(map[string]any); c == nil || ok && len(cm) == 0 {
		delete(out, keys[0])
	} else {
		out[keys[0]] = c
	}
	return out
}

// checkEdit makes sure that an edit changed only the entry: before and
// after are equal outside it, and after holds want (nil: no entry).
func checkEdit(f format, before, after []byte, keys []string, name string, want entry) error {
	b, err := f.decode(before)
	if err != nil {
		return err
	}
	a, err := f.decode(after)
	if err != nil {
		return fmt.Errorf("the edited file does not parse: %w", err)
	}
	nb, err := normalize(b)
	if err != nil {
		return err
	}
	na, err := normalize(a)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(without(nb, keys, name), without(na, keys, name)) {
		return errors.New("the edit would change more than the knoll entry")
	}
	got, ok := lookup(na, append(append([]string{}, keys...), name))
	switch {
	case want == nil && ok:
		return errors.New("the knoll entry is still in the file")
	case want != nil:
		w, err := normalize(want)
		if err != nil {
			return err
		}
		if !ok || !reflect.DeepEqual(got, w) {
			return errors.New("the edited file does not hold the new knoll entry")
		}
	}
	return nil
}

// readConfig reads a config file; a missing file is empty.
func readConfig(path string) (data []byte, exists bool, err error) {
	data, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

const backupSuffix = ".knoll-backup"

// writeConfig backs up path once (before the first change) and writes data
// atomically, with the mode of the old file. A path that is a symbolic link
// is written at its target.
func writeConfig(path string, data []byte) error {
	target := path
	if t, err := filepath.EvalSymlinks(path); err == nil {
		target = t
	}
	mode := fs.FileMode(0o600)
	old, err := os.ReadFile(target)
	switch {
	case err == nil:
		if st, err := os.Stat(target); err == nil {
			mode = st.Mode().Perm()
		}
		if _, err := os.Lstat(path + backupSuffix); errors.Is(err, fs.ErrNotExist) {
			if err := os.WriteFile(path+backupSuffix, old, mode); err != nil {
				return fmt.Errorf("back up %s: %w", path, err)
			}
		}
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
	default:
		return err
	}
	return configfile.WriteAtomic(target, data, mode)
}

// commandOf is the program of an entry value: command, cmd (Goose) or the
// first element of a command list (OpenCode).
func commandOf(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, k := range []string{"command", "cmd"} {
		switch c := m[k].(type) {
		case string:
			return c
		case []any:
			if len(c) > 0 {
				s, _ := c[0].(string)
				return s
			}
		}
	}
	return ""
}

func keyPath(keys []string, name string) string {
	return strings.Join(append(append([]string{}, keys...), name), ".")
}
