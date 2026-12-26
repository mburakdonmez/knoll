package runner

import (
	"context"
	"encoding/binary"
	"io"
	"io/fs"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// screenBackend is the fake engine with a VNC server that has a screen of 64 x 64 and sends no frame.
type screenBackend struct {
	*fakeBackend
	onDial  atomic.Pointer[func()] // runs one time, at the next Dial
	onSweep atomic.Pointer[func()] // runs one time, when the runner looks for old encoder containers
}

func (b *screenBackend) Dial(context.Context, string, int) (net.Conn, error) {
	if f := b.onDial.Swap(nil); f != nil {
		(*f)()
	}
	client, server := net.Pipe()
	go func() {
		read := func(n int64) { _, _ = io.CopyN(io.Discard, server, n) }
		_, _ = io.WriteString(server, "RFB 003.008\n")
		read(12)
		_, _ = server.Write([]byte{1, 2}) // one security type: a password
		read(1)
		_, _ = server.Write(make([]byte, 16)) // the challenge
		read(16)
		_, _ = server.Write([]byte{0, 0, 0, 0}) // the password is right
		read(1)
		screen := make([]byte, 24)
		binary.BigEndian.PutUint16(screen, 64)
		binary.BigEndian.PutUint16(screen[2:], 64)
		binary.BigEndian.PutUint32(screen[20:], 1)
		_, _ = server.Write(append(screen, 'x'))
		_, _ = io.Copy(io.Discard, server)
	}()
	return client, nil
}

func (b *screenBackend) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	if labels[labelRecorder] != "" {
		if f := b.onSweep.Swap(nil); f != nil {
			(*f)()
		}
	}
	return b.fakeBackend.List(ctx, labels)
}

func (b *screenBackend) encoders() (n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.conts {
		if c.Labels[labelRecording] != "" {
			n++
		}
	}
	return n
}

func recordFiles(t *testing.T, r *Runner) (files []string) {
	t.Helper()
	err := filepath.WalkDir(r.recordRoot(), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, filepath.Base(path))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// closeStarts closes r in the background, and returns when r refuses new work. At the end of the test, r.ctx ends before
// the Close of newTestRunner: a job that a fault keeps ends too.
func closeStarts(t *testing.T, r *Runner) (closed chan struct{}) {
	t.Cleanup(r.cancel)
	closed = make(chan struct{})
	go func() { r.Close(); close(closed) }()
	for !r.shuttingDown() {
		time.Sleep(time.Millisecond)
	}
	return closed
}

func desktopDen(t *testing.T, r *Runner) model.Den {
	t.Helper()
	den, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindDesktop, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	return waitState(t, r, den.ID, model.StateRunning)
}

// The runner closes while StartRecording starts the encoder. The caller gets an error, and nothing records: no job, no
// encoder container, no file, no live recording. The store never gets the recording, so the next runner continues nothing.
func TestStartRecordingDuringClose(t *testing.T) {
	ctx := context.Background()
	q := jobs.New("node")
	t.Cleanup(q.Close)
	b := &screenBackend{fakeBackend: seedImages(newFake())}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, b), Config{Jobs: q})
	den := desktopDen(t, r)
	rows := func() int {
		rows, err := r.store.Recordings(ctx, "")
		if err != nil {
			t.Error(err)
		}
		return len(rows)
	}

	var closed chan struct{}
	release := func() {} // until then, Close waits and the store is open
	t.Cleanup(func() {   // before the Close of the runner, which waits for the release
		b.mu.Lock()
		b.onRemove = nil
		b.mu.Unlock()
		release()
	})
	stop := func() {
		done, _ := r.track()
		release = sync.OnceFunc(done)
		closed = closeStarts(t, r)
	}
	b.onDial.Store(&stop)
	// The refusal removes the encoder, and later the live recording. Look at the store between the two: a row that is
	// deleted again is wrong too, because the store can close before the delete.
	var l *liveRec
	seen := make(chan bool, 1)
	b.mu.Lock()
	b.onRemove = sync.OnceFunc(func() {
		r.recMu.Lock()
		for _, l = range r.recs {
		}
		go func() {
			defer r.recMu.Unlock()
			saved := false
			for i := 0; i < 20 && !saved; i++ {
				time.Sleep(5 * time.Millisecond)
				saved = rows() > 0
			}
			seen <- saved
		}()
	})
	b.mu.Unlock()
	rc, err := r.StartRecording(ctx, den.ID, model.RecordingRequest{}, "u1")
	if Code(err) != model.ErrUnavailable {
		t.Fatalf("recording %+v, err %v", rc, err)
	}
	if within(t, "the removal of the encoder", seen) || rows() != 0 {
		t.Error("the store got the refused recording")
	}
	if js, files, n := q.List(), recordFiles(t, r), b.encoders(); len(js) != 0 || len(files) != 0 || n != 0 {
		t.Errorf("jobs %+v, files %v, %d encoder containers", js, files, n)
	}
	select {
	case <-l.done:
	default:
		t.Error("a stop of the recording would wait")
	}
	if r.live(l.rec.ID) != nil {
		t.Error("the den shows a recording")
	}
	release()
	within(t, "the end of Close", closed)
}

// The runner closes while it starts the next part of a recording. The part leaves nothing, and the runner does not try
// again. The recording does not change, so the next runner continues it.
func TestContinueRecordingDuringClose(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	b := &screenBackend{fakeBackend: seedImages(newFake())}
	r := newEngineTestRunner(t, home, twoEngines(nil, b), Config{})
	rc, err := r.StartRecording(ctx, desktopDen(t, r).ID, model.RecordingRequest{}, "u1")
	if err != nil {
		t.Fatal(err)
	}
	r.Close()

	var r2 *Runner
	var closed chan struct{}
	ready, busy, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	again, ended := make(chan struct{}), make(chan struct{})
	retry, sweep := func() { close(again) }, func() { close(ended) } // the sweep comes after the last recording
	stop := func() {
		<-ready
		closed = closeStarts(t, r2)
		b.onSweep.Store(&sweep)
		b.onDial.Store(&retry)
	}
	b.onDial.Store(&stop)
	q := jobs.New("node")
	t.Cleanup(q.Close)
	r2 = newEngineTestRunner(t, home, twoEngines(nil, b), Config{Jobs: q})
	start, free := sync.OnceFunc(func() { close(ready) }), sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() { start(); free() }) // before the Close of the runner, which waits for both
	if _, err := r2.enqueue(jobs.Spec{Kind: model.JobImageBuild, Run: r2.jobRun(func(ctx context.Context, _ func(*model.Progress)) error {
		close(busy)
		<-ctx.Done()
		<-release // Close waits for this job, so it does not end the work of the runner yet
		return ctx.Err()
	})}); err != nil {
		t.Fatal(err)
	}
	within(t, "the start of the job", busy)
	start()
	select {
	case <-ended:
	case <-again:
		t.Error("the runner tries again after Close")
	case <-time.After(10 * time.Second):
		t.Fatal("the runner does not end the recording")
	}
	got, err := r2.store.Recording(ctx, rc.ID)
	if err != nil {
		t.Error(err)
	}
	if files, n := recordFiles(t, r2), b.encoders(); got.State != model.RecordingRunning || len(got.Parts) != 1 || len(files) != 1 || n != 0 {
		t.Errorf("recording %s with %d parts, files %v, %d encoder containers", got.State, len(got.Parts), files, n)
	}
	free()
	within(t, "the end of Close", closed)
}
