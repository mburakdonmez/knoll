package engine

import (
	"encoding/json"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

func refused(format string, args ...any) error {
	return roothelper.Errorf(roothelper.CodeRefused, format, args...)
}

// checkDockerConfig refuses a change of the daemon config that is not a gVisor runtime of Knoll.
func checkDockerConfig(cur, next, bak []byte, dir string) error {
	ck, err := configKeys(cur)
	if err != nil {
		return err
	}
	nk, err := configKeys(next)
	if err != nil {
		return refused("%v", err)
	}
	for _, m := range []map[string]json.RawMessage{ck, nk} {
		for k := range m {
			if k != "runtimes" && !sameJSON(ck[k], nk[k]) {
				return refused("the change touches %q: the helper changes only runtimes", k)
			}
		}
	}
	bk, _ := configKeys(bak)
	crt, _ := runtimesOf(ck)
	brt, _ := runtimesOf(bk)
	nrt, err := runtimesOf(nk)
	if err != nil {
		return refused("%v", err)
	}
	for name, v := range nrt {
		if sameJSON(v, crt[name]) || sameJSON(v, brt[name]) {
			continue
		}
		var rt struct {
			Path string `json:"path"`
		}
		if name == "runsc" && json.Unmarshal(v, &rt) == nil {
			if _, ok := releaseIn(dir, rt.Path); ok {
				continue
			}
		}
		return refused("the runtime %q is not a gVisor runtime of Knoll in %s", name, dir)
	}
	return nil
}
