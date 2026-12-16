package runner

import (
	"context"
	"io"
	"net"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// liveBackend forwards to the backend of the active engine. Switching engines
// replaces it without a restart; with no engine every call fails with
// backend.ErrUnavailable.
type liveBackend struct {
	mu  sync.RWMutex
	cur backend.Backend
}

var _ backend.Backend = (*liveBackend)(nil)

// set installs b (nil detaches) and closes the previous backend.
func (l *liveBackend) set(b backend.Backend) {
	l.mu.Lock()
	old := l.cur
	l.cur = b
	l.mu.Unlock()
	if old != nil && old != b {
		old.Close()
	}
}

func (l *liveBackend) get() (backend.Backend, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.cur == nil {
		return nil, backend.ErrUnavailable
	}
	return l.cur, nil
}

func (l *liveBackend) attached() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.cur != nil
}

func (l *liveBackend) Name() string { return "docker" }

func (l *liveBackend) Close() error {
	l.set(nil)
	return nil
}

func (l *liveBackend) Info(ctx context.Context) (backend.EngineInfo, error) {
	b, err := l.get()
	if err != nil {
		return backend.EngineInfo{}, err
	}
	return b.Info(ctx)
}

func (l *liveBackend) ImageExists(ctx context.Context, ref string) (bool, error) {
	b, err := l.get()
	if err != nil {
		return false, err
	}
	return b.ImageExists(ctx, ref)
}

func (l *liveBackend) ListImages(ctx context.Context, repository string) ([]backend.Image, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.ListImages(ctx, repository)
}

func (l *liveBackend) RemoveImage(ctx context.Context, ref string) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.RemoveImage(ctx, ref)
}

func (l *liveBackend) AllImages(ctx context.Context) ([]backend.Image, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.AllImages(ctx)
}

func (l *liveBackend) RemoveImageID(ctx context.Context, id string) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.RemoveImageID(ctx, id)
}

func (l *liveBackend) TagImage(ctx context.Context, source, ref string) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.TagImage(ctx, source, ref)
}

func (l *liveBackend) PullImage(ctx context.Context, ref string, progress func(backend.ImageProgress)) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.PullImage(ctx, ref, progress)
}

func (l *liveBackend) BuildImage(ctx context.Context, ref string, buildContext io.Reader, progress func(backend.ImageProgress)) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.BuildImage(ctx, ref, buildContext, progress)
}

func (l *liveBackend) LoadImage(ctx context.Context, archive io.Reader, progress func(backend.ImageProgress)) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.LoadImage(ctx, archive, progress)
}

func (l *liveBackend) Create(ctx context.Context, spec backend.Spec) (string, error) {
	b, err := l.get()
	if err != nil {
		return "", err
	}
	return b.Create(ctx, spec)
}

func (l *liveBackend) Start(ctx context.Context, id string) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.Start(ctx, id)
}

func (l *liveBackend) Stop(ctx context.Context, id string, grace time.Duration) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.Stop(ctx, id, grace)
}

func (l *liveBackend) Remove(ctx context.Context, id string) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.Remove(ctx, id)
}

func (l *liveBackend) Inspect(ctx context.Context, id string) (backend.Container, error) {
	b, err := l.get()
	if err != nil {
		return backend.Container{}, err
	}
	return b.Inspect(ctx, id)
}

func (l *liveBackend) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.List(ctx, labels)
}

func (l *liveBackend) SetRestart(ctx context.Context, id string, restart bool) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.SetRestart(ctx, id, restart)
}

func (l *liveBackend) RemoveVolumes(ctx context.Context, labels map[string]string) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.RemoveVolumes(ctx, labels)
}

func (l *liveBackend) Exec(ctx context.Context, id string, opts backend.ExecOptions) (backend.ExecResult, error) {
	b, err := l.get()
	if err != nil {
		return backend.ExecResult{}, err
	}
	return b.Exec(ctx, id, opts)
}

func (l *liveBackend) PTY(ctx context.Context, id string, opts backend.PTYOptions) (backend.PTY, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.PTY(ctx, id, opts)
}

func (l *liveBackend) Dial(ctx context.Context, id string, port int) (net.Conn, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.Dial(ctx, id, port)
}

func (l *liveBackend) Forward(ctx context.Context, id string, port int) (backend.Conn, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.Forward(ctx, id, port)
}

func (l *liveBackend) ForwardUDP(ctx context.Context, id string, port int) (backend.DatagramConn, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.ForwardUDP(ctx, id, port)
}

func (l *liveBackend) Logs(ctx context.Context, id string, tail int) (io.ReadCloser, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.Logs(ctx, id, tail)
}

func (l *liveBackend) Stats(ctx context.Context, id string) (backend.ContainerStats, error) {
	b, err := l.get()
	if err != nil {
		return backend.ContainerStats{}, err
	}
	return b.Stats(ctx, id)
}

func (l *liveBackend) DiskUsage(ctx context.Context) (backend.DiskUsage, error) {
	b, err := l.get()
	if err != nil {
		return backend.DiskUsage{}, err
	}
	return b.DiskUsage(ctx)
}

func (l *liveBackend) Listen(ctx context.Context, id string, spec backend.ListenSpec) (backend.Listener, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.Listen(ctx, id, spec)
}

func (l *liveBackend) ForwardUnix(ctx context.Context, id, path string) (backend.Conn, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.ForwardUnix(ctx, id, path)
}

func (l *liveBackend) Commit(ctx context.Context, containerID, ref string, changes []string, pause bool) (string, error) {
	b, err := l.get()
	if err != nil {
		return "", err
	}
	return b.Commit(ctx, containerID, ref, changes, pause)
}

func (l *liveBackend) SaveImage(ctx context.Context, ref string) (io.ReadCloser, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.SaveImage(ctx, ref)
}

func (l *liveBackend) InspectImage(ctx context.Context, ref string) (backend.Image, error) {
	b, err := l.get()
	if err != nil {
		return backend.Image{}, err
	}
	return b.InspectImage(ctx, ref)
}

func (l *liveBackend) CopyFrom(ctx context.Context, containerID, path string) (io.ReadCloser, error) {
	b, err := l.get()
	if err != nil {
		return nil, err
	}
	return b.CopyFrom(ctx, containerID, path)
}

func (l *liveBackend) CopyTo(ctx context.Context, containerID, dir string, tar io.Reader) error {
	b, err := l.get()
	if err != nil {
		return err
	}
	return b.CopyTo(ctx, containerID, dir, tar)
}
