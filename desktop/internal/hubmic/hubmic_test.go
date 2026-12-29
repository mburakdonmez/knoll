//go:build darwin && cgo

package hubmic

import (
	"testing"

	_ "github.com/wailsapp/wails/v3/pkg/application" // the window delegate that Allow changes
)

// Wails can rename its delegate: then Allow is false, and no page of the app gets the microphone.
func TestOnlyTheHubGetsTheMicrophone(t *testing.T) {
	const (
		camera, microphone, both = 0, 1, 2 // WKMediaCaptureType
		grant, deny              = 1, 2    // WKPermissionDecision
	)
	const hub = "http://127.0.0.1:7777"
	if !Allow(hub) {
		t.Fatal("the window delegate of Wails does not answer for the microphone")
	}
	for name, tc := range map[string]struct {
		page, frame string
		what, want  int
	}{
		"hub":                 {hub, hub, microphone, grant},
		"camera of the hub":   {hub, hub, camera, deny},
		"both of the hub":     {hub, hub, both, deny},
		"another port":        {"http://127.0.0.1:7778", "http://127.0.0.1:7778", microphone, deny},
		"another host":        {"http://localhost:7777", "http://localhost:7777", microphone, deny},
		"another scheme":      {"https://127.0.0.1:7777", "https://127.0.0.1:7777", microphone, deny},
		"a page of the web":   {"https://example.com", "https://example.com", microphone, deny},
		"a frame in the hub":  {hub, "https://example.com", microphone, deny},
		"the hub in a frame":  {"https://example.com", hub, microphone, deny},
		"a name with the hub": {"http://127.0.0.1:77770", "http://127.0.0.1:77770", microphone, deny},
		"no origin":           {"", "", microphone, deny}, // a page in a sandbox
	} {
		if got := testAsk(tc.page, tc.frame, tc.what); got != tc.want {
			t.Errorf("%s: decision %d, want %d", name, got, tc.want)
		}
	}

	Allow("http://127.0.0.1:80")
	if got := testAsk("http://127.0.0.1", "http://127.0.0.1", microphone); got != grant {
		t.Errorf("hub on port 80: decision %d, want %d", got, grant)
	}
	if got := testAsk(hub, hub, microphone); got != deny {
		t.Errorf("another port than 80: decision %d, want %d", got, deny)
	}
}
