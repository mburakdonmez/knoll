package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The identity is the ID and the storage driver of docker info, and nothing else.
func TestInfoIdentity(t *testing.T) {
	var info map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		if strings.HasSuffix(r.URL.Path, "/info") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(info)
		}
	}))
	defer srv.Close()
	b, err := New("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	identity := func(change map[string]any) string {
		t.Helper()
		info = map[string]any{"ID": "e1", "Driver": "overlay2", "Name": "studio", "ServerVersion": "28.0.0", "OperatingSystem": "Docker Desktop", "OSType": "linux"}
		for k, v := range change {
			info[k] = v
		}
		got, err := b.Info(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return got.Identity
	}
	first := identity(nil)
	if first == "" || identity(nil) != first {
		t.Fatalf("identity %q", first)
	}
	if got := identity(map[string]any{"Name": "linux-box", "ServerVersion": "29.0.0", "OperatingSystem": "Debian", "KernelVersion": "7"}); got != first {
		t.Errorf("an update makes another identity: %q, before %q", got, first)
	}
	if got := identity(map[string]any{"ID": "e2"}); got == first {
		t.Error("another ID has the same identity")
	}
	if got := identity(map[string]any{"Driver": "overlayfs"}); got == first {
		t.Error("another storage driver has the same identity")
	}
	if got := identity(map[string]any{"ID": ""}); got != "" {
		t.Errorf("without an ID the identity is %q", got)
	}
}
