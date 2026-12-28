package runner

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// soundProgram is the sound helper of a desktop den. The node runs it once for each listener, so an old den needs only
// the package pulseaudio, and a fix needs no new image.
//
//go:embed sound.py
var soundProgram string

const (
	soundScript = `command -v python3 >/dev/null 2>&1 || { echo "knoll-snd none" >&2; exit 1; }; exec python3 -I -c "$0" "$@"`
	soundPrefix = "knoll-snd "
	// soundProto is the protocol of the sound connections in portConns: they have no port, and they close with the den.
	soundProto = "speaker"
	// MaxListeners is the number of open speaker connections of one den.
	MaxListeners = 8
)

// Codecs of the den sound: 20 ms frames of stereo Opus at 48 kHz, or of 16 bit PCM at 24 kHz.
const (
	CodecOpus = "opus"
	CodecPCM  = "pcm"
)

// Errors of OpenSpeaker.
var (
	ErrNoSoundServer    = errors.New("no sound server in the den")
	ErrTooManyListeners = errors.New("too many listeners")
)

// CheckSpeaker reports whether den id is a running desktop den that the caller sees.
func (r *Runner) CheckSpeaker(ctx context.Context, id string) error {
	_, _, err := r.desktop(ctx, id)
	return err
}

// OpenSpeaker starts the sound helper in a running desktop den. It returns the frames of sound.py and their codec: pcm
// also when the den cannot do codec. The connection closes with the den (ReasonStopped).
func (r *Runner) OpenSpeaker(ctx context.Context, id, codec string) (PortConn, string, error) {
	rec, be, err := r.desktop(ctx, id)
	if err != nil {
		return nil, "", err
	}
	end, ok := r.addListener(rec.ID)
	if !ok {
		return nil, "", ErrTooManyListeners
	}
	user, _ := execDefaults(rec, "", "")
	conn, status, err := be.Stream(ctx, rec.ContainerID, backend.StreamOptions{
		Name: "sound helper", User: user, Prefix: soundPrefix,
		Cmd: []string{"/bin/sh", "-c", soundScript, soundProgram, codec, images.SoundConfig},
	})
	if conn == nil {
		end()
		if err != nil {
			return nil, "", err
		}
		if status == "none" {
			return nil, "", ErrNoSoundServer
		}
		return nil, "", fmt.Errorf("sound helper of den %s: %.200q", rec.Name, strings.TrimPrefix(status, "err "))
	}
	c := &portConn{Conn: soundConn{conn, end}, key: portKey{rec.ID, 0, soundProto}, kind: soundProto, owner: &r.portConns, done: make(chan struct{})}
	c.last.Store(r.now().UnixNano())
	r.portConns.add(c)
	r.touch(rec.ID)
	f := strings.Fields(status) // ok <pid> <codec>, from the den
	if len(f) != 3 || f[2] != CodecOpus && f[2] != CodecPCM {
		_ = c.Close()
		return nil, "", fmt.Errorf("sound helper of den %s: unexpected answer %.200q", rec.Name, status)
	}
	return c, f[2], nil
}

// Running reports whether the container of den id runs now. An error counts as running: it proves nothing.
func (r *Runner) Running(ctx context.Context, id string) bool {
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return Code(err) != model.ErrConflict && Code(err) != model.ErrNotFound
	}
	c, err := be.Inspect(ctx, rec.ContainerID)
	return err != nil && !errors.Is(err, backend.ErrNotFound) || c.Running
}

// addListener counts one more listener of den id until end runs, unless the den has MaxListeners.
func (r *Runner) addListener(id string) (end func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listeners[id] >= MaxListeners {
		return nil, false
	}
	r.listeners[id]++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.listeners[id]--; r.listeners[id] <= 0 {
			delete(r.listeners, id)
		}
	}, true
}

// soundConn ends the count of a listener. Its portConn closes it once.
type soundConn struct {
	backend.Conn
	end func()
}

func (c soundConn) Close() error {
	c.end()
	return c.Conn.Close()
}
