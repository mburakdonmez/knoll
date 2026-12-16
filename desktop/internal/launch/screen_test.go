package launch

import "testing"

func TestScreenPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/dens/n1/b1/screen":           true,
		"/dens/a%40b%3Ar/b1/screen":    true,
		"/dens/n1/b1":                  false,
		"/dens/n1/b1/screen/x":         false,
		"/dens//b1/screen":             false,
		"/settings":                    false,
		"/dens/n1/b1/screen?x=1":       false,
		"https://evil/dens/n/b/screen": false,
	} {
		if got := ScreenPath(p); got != want {
			t.Errorf("ScreenPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestWindowSize(t *testing.T) {
	for _, c := range [][3]int{{0, 1280, 1280}, {100, 800, 320}, {1440, 800, 1440}, {9000, 800, 4096}} {
		if got := WindowSize(c[0], c[1]); got != c[2] {
			t.Errorf("WindowSize(%d, %d) = %d, want %d", c[0], c[1], got, c[2])
		}
	}
}
