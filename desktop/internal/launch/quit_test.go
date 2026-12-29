package launch

import "testing"

func TestQuitAsks(t *testing.T) {
	for _, c := range []struct {
		name string
		q    Quit
		want bool
	}{
		{"the user quits an app with a relay", Quit{RelayHere: true}, true},
		{"no relay, or the relay of another server", Quit{}, false},
		{"a signal, an update or the self-check", Quit{RelayHere: true, Decided: true}, false},
		{"a logout or shutdown", Quit{RelayHere: true, SessionEnds: true}, false},
		{"a hidden test run", Quit{RelayHere: true, Hidden: true}, false},
	} {
		if got := c.q.Ask(); got != c.want {
			t.Errorf("%s: ask = %v, want %v", c.name, got, c.want)
		}
	}
}
