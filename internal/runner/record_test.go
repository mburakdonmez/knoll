package runner

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// screenBackend is the fake engine with a VNC server that has a screen of 64 x 64 and sends no frame.
type screenBackend struct {
	*fakeBackend
	onDial atomic.Pointer[func()] // runs one time, at the next Dial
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

// The runner closes while StartRecording starts the encoder. The caller gets an error, and nothing records: no job, no
// encoder container, no file.
func TestStartRecordingDuringClose(t *testing.T) {
	ctx := context.Background()
	q := jobs.New("node")
	t.Cleanup(q.Close)
	b := &screenBackend{fakeBackend: seedImages(newFake())}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, b), Config{Jobs: q})
	den, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindDesktop, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, den.ID, model.StateRunning)
	stop := func() { r.Close() }
	b.onDial.Store(&stop)
	rc, err := r.StartRecording(ctx, den.ID, model.RecordingRequest{}, "u1")
	if Code(err) != model.ErrUnavailable {
		t.Fatalf("recording %+v, err %v", rc, err)
	}
	if js := q.List(); len(js) != 0 {
		t.Fatalf("jobs %+v", js)
	}
	b.mu.Lock()
	for _, c := range b.conts {
		if c.Labels[labelRecording] != "" {
			t.Error("the encoder container stays")
		}
	}
	b.mu.Unlock()
	files, err := os.ReadDir(r.recordRoot())
	for _, f := range files {
		if f.IsDir() { // a folder for each den
			sub, _ := os.ReadDir(r.recordRoot() + "/" + f.Name())
			files = append(files, sub...)
		}
	}
	for _, f := range files {
		if !f.IsDir() {
			t.Errorf("the file %s stays (%v)", f.Name(), err)
		}
	}
}
