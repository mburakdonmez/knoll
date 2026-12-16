package update

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// rootSocket is a short socket path (macOS limits it to 104 bytes).
func rootSocket(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		var b [6]byte
		rand.Read(b[:])
		return `\\.\pipe\knoll-root-test-` + hex.EncodeToString(b[:])
	}
	dir, err := os.MkdirTemp("/tmp", "wrh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

// serveRoot runs a helper with h for this user on a new socket.
func serveRoot(t *testing.T, cfg *roothelper.Config, h roothelper.Handlers) *roothelper.Client {
	t.Helper()
	if cfg.Socket == "" {
		cfg.Socket = rootSocket(t)
	}
	if len(cfg.Users) == 0 {
		cfg.Users = []roothelper.User{{UID: os.Getuid()}}
	}
	l, err := roothelper.Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { (&roothelper.Server{Config: cfg, Handlers: h, Version: "v0.2.90"}).Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &roothelper.Client{Path: cfg.Socket}
}

// noRoot is a machine without the root helper and without a way to set it up: tests never probe the host.
func noRoot(t *testing.T) *Root {
	return &Root{
		Client: &roothelper.Client{Path: filepath.Join(t.TempDir(), "no-helper.sock")},
		System: func(context.Context) roothelper.SetupSystem { return roothelper.SetupSystem{} },
	}
}
