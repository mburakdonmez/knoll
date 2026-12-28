package hubmic

import "testing"

func TestOrigin(t *testing.T) {
	for hub, want := range map[string]string{
		"http://127.0.0.1:7777": "http://127.0.0.1:7777",
		"http://127.0.0.1:7780": "http://127.0.0.1:7780",
		"http://127.0.0.1:80":   "http://127.0.0.1",
		"http://Localhost:7777": "http://localhost:7777",
		"http://[::1]:7777":     "http://[::1]:7777",
	} {
		if got := origin(hub); got != want {
			t.Errorf("origin(%q) = %q, want %q", hub, got, want)
		}
	}
}
