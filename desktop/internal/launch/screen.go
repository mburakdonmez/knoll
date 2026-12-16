package launch

import "strings"

// ScreenPath reports whether p is the screen route of the UI: /dens/<node>/<id>/screen.
func ScreenPath(p string) bool {
	parts := strings.Split(p, "/")
	return len(parts) == 5 && parts[0] == "" && parts[1] == "dens" && parts[2] != "" && parts[3] != "" && parts[4] == "screen" &&
		!strings.ContainsAny(p, "?#\\")
}

// WindowSize keeps a window side between 320 and 4096 pixels; 0 takes def.
func WindowSize(v, def int) int {
	switch {
	case v <= 0:
		return def
	case v < 320:
		return 320
	case v > 4096:
		return 4096
	}
	return v
}
