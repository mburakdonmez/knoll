package engine

import (
	"testing"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// The root helper writes a Docker daemon config only when the change is a gVisor runtime of Knoll:
// another runtime (a binary that dockerd runs as root) or another key is refused.
func TestCheckDockerConfig(t *testing.T) {
	const dir = "/usr/local/lib/knoll/gvisor"
	cur := `{"bridge":"dgv0","runtimes":{"crun":{"path":"/usr/bin/crun"}}}`
	ours := `{"bridge":"dgv0","runtimes":{"crun":{"path":"/usr/bin/crun"},"runsc":{"path":"` + dir + `/20261019.0/runsc","runtimeArgs":["--platform=systrap"]}}}`
	for _, c := range []struct {
		name, cur, next, bak string
		ok                   bool
	}{
		{"add the runsc of Knoll", cur, ours, "", true},
		{"take it out again", ours, cur, "", true},
		{"remove a config of only Knoll", `{"runtimes":{"runsc":{"path":"` + dir + `/1/runsc"}}}`, "", "", true},
		{"restore the runsc of the backup", ours, `{"bridge":"dgv0","runtimes":{"runsc":{"path":"/opt/runsc"}}}`, `{"runtimes":{"runsc":{"path":"/opt/runsc"}}}`, true},
		{"a runsc outside the folder", cur, `{"bridge":"dgv0","runtimes":{"runsc":{"path":"/home/u/runsc"}}}`, "", false},
		{"a runsc that climbs out", cur, `{"bridge":"dgv0","runtimes":{"runsc":{"path":"` + dir + `/../../../../tmp/runsc"}}}`, "", false},
		{"another runtime", cur, `{"bridge":"dgv0","runtimes":{"evil":{"path":"` + dir + `/1/runsc"}}}`, "", false},
		{"another key", cur, `{"bridge":"dgv0","hosts":["tcp://0.0.0.0:2375"],"runtimes":{"crun":{"path":"/usr/bin/crun"}}}`, "", false},
		{"remove a config with other keys", cur, "", "", false},
		{"not JSON", cur, "{", "", false},
	} {
		err := checkDockerConfig([]byte(c.cur), []byte(c.next), []byte(c.bak), dir)
		if (err == nil) != c.ok || (err != nil && !roothelper.IsCode(err, roothelper.CodeRefused)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
