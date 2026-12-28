package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// soundPortProgram listens on soundPort of a desktop den and runs soundProgram, the sound helper, for each connection. The
// node starts it when one comes, so an old den needs only the package pulseaudio, and a fix needs no new image.
var (
	//go:embed soundport.py
	soundPortProgram string
	//go:embed sound.py
	soundProgram string
)

const (
	soundScript = `command -v python3 >/dev/null 2>&1 || { echo none; exit 1; }; exec python3 -I -c "$0" "$@"`
	// soundPort is below the ports that Linux and gVisor give to outgoing connections.
	soundPort = 14713
	// The modes of the helper, and the protocols of the sound connections in portConns: they have no port, and they
	// close with the den.
	soundSpeaker    = "speaker"
	soundMicrophone = "microphone"
	// MaxListeners is the number of open speaker connections of one den, MaxMicrophones the one of its microphones.
	MaxListeners   = 8
	MaxMicrophones = 4
)

// Codecs of the den sound: 20 ms frames of Opus at 48 kHz, or of 16 bit PCM at 24 kHz. The speaker is stereo, the
// microphone mono.
const (
	CodecOpus = "opus"
	CodecPCM  = "pcm"
)

// soundStart is the time limit of the exec that starts the sound port, for the node and in the den.
var soundStart = 30 * time.Second

// Time limits of a sound connection.
const (
	soundDial   = 5 * time.Second  // a connection to a new sound port, with its proof
	soundRedial = time.Second      // the same for one that worked before and can be gone
	soundStatus = 30 * time.Second // the status of the helper: the sound server can start first
)

// Errors of OpenSpeaker and OpenMicrophone.
var (
	ErrNoSoundServer      = errors.New("no sound server in the den")
	ErrTooManyListeners   = errors.New("too many listeners")
	ErrTooManyMicrophones = errors.New("too many microphones")
	ErrNoSoundPort        = errors.New("the node cannot reach the sound port of the den")
	ErrSoundPortBusy      = errors.New("another program has the sound port of the den")
)

// soundServer is what the node knows about the sound port of a den. The key is only here and in the memory of the den.
type soundServer struct {
	starting chan struct{} // holds one value while the node starts a sound port
	key      []byte        // of the sound port that answered last; under Runner.mu
}

// CheckSound reports whether den id is a running desktop den that the caller sees.
func (r *Runner) CheckSound(ctx context.Context, id string) error {
	_, _, err := r.desktop(ctx, id)
	return err
}

// OpenSpeaker starts the sound helper in a running desktop den. It returns the frames of sound.py and their codec: pcm
// also when the den cannot do codec. The connection closes with the den (ReasonStopped).
func (r *Runner) OpenSpeaker(ctx context.Context, id, codec string) (PortConn, string, error) {
	return r.openHelper(ctx, id, codec, soundSpeaker, MaxListeners, ErrTooManyListeners)
}

// OpenMicrophone is OpenSpeaker for the other direction: the helper plays the frames of the caller on the microphone of
// the den, and returns heartbeats and acks.
func (r *Runner) OpenMicrophone(ctx context.Context, id, codec string) (PortConn, string, error) {
	return r.openHelper(ctx, id, codec, soundMicrophone, MaxMicrophones, ErrTooManyMicrophones)
}

func (r *Runner) openHelper(ctx context.Context, id, codec, mode string, most int, tooMany error) (PortConn, string, error) {
	rec, be, err := r.desktop(ctx, id)
	if err != nil {
		return nil, "", err
	}
	key := portKey{rec.ID, 0, mode}
	end, ok := r.addSound(key, most)
	if !ok {
		return nil, "", tooMany
	}
	user, _ := execDefaults(rec, "", "")
	conn, status, err := r.openSound(ctx, be, rec.ID, rec.ContainerID, user, codec+" "+mode)
	if err != nil {
		end()
		return nil, "", fmt.Errorf("sound of den %s: %w", rec.Name, err)
	}
	conn.end, conn.touch = end, func() { r.touch(rec.ID) }
	got, ok := strings.CutPrefix(status, "ok ") // from the den
	if !ok || got != CodecOpus && got != CodecPCM {
		_ = conn.Close()
		if status == "none" {
			return nil, "", ErrNoSoundServer
		}
		return nil, "", fmt.Errorf("sound helper of den %s: %.200q", rec.Name, status)
	}
	c := &portConn{Conn: conn, key: key, kind: mode, owner: &r.portConns, done: make(chan struct{})}
	c.last.Store(r.now().UnixNano())
	r.portConns.add(c)
	r.touch(rec.ID)
	return c, got, nil
}

// openSound connects to the sound port of a den, and starts it first when it does not run. words are the arguments of the
// helper. It returns the first line of the helper.
func (r *Runner) openSound(ctx context.Context, be backend.Backend, id, container, user, words string) (*soundConn, string, error) {
	conn, err := r.connectSound(ctx, be, id, container, user, words)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, soundStatus)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	line, err := conn.r.ReadSlice('\n')
	status := strings.TrimSpace(string(line))
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		_ = conn.Conn.Close()
		return nil, "", fmt.Errorf("the sound helper gave no status: %w", err)
	}
	return conn, status, nil
}

func (r *Runner) connectSound(ctx context.Context, be backend.Backend, id, container, user, words string) (*soundConn, error) {
	r.mu.Lock()
	s := r.sounds[id]
	if s == nil {
		s = &soundServer{starting: make(chan struct{}, 1)}
		r.sounds[id] = s
	}
	key := s.key
	r.mu.Unlock()
	if key != nil {
		if conn, err := dialSound(ctx, be, container, key, words, soundRedial); err == nil || ctx.Err() != nil {
			return conn, err
		}
	}
	select {
	case s.starting <- struct{}{}:
		defer func() { <-s.starting }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	r.mu.Lock()
	now := s.key
	r.mu.Unlock()
	if !bytes.Equal(now, key) { // another call started a sound port in the meantime
		if conn, err := dialSound(ctx, be, container, now, words, soundRedial); err == nil || ctx.Err() != nil {
			return conn, err
		}
	}
	key = make([]byte, 32)
	_, _ = rand.Read(key)
	if err := startSound(ctx, be, container, user, key); err != nil {
		return nil, err
	}
	conn, err := dialSound(ctx, be, container, key, words, soundDial)
	if err != nil {
		// The port is open, so there is no way to it. Another computer can answer at the address of the container. A den
		// with a published port has a way, and there the next try can work.
		if c, ierr := be.Inspect(ctx, container); ierr == nil && c.Running && !slices.Contains(c.Ports, soundPort) {
			err = fmt.Errorf("%w: %w", ErrNoSoundPort, err)
		}
		return nil, err
	}
	r.mu.Lock()
	s.key = key
	r.mu.Unlock()
	return conn, nil
}

// startSound starts the sound port in the den, with a short exec. It replaces one that the node does not know. The key
// goes over stdin: the arguments and the environment of a program are open to others.
func startSound(ctx context.Context, be backend.Backend, container, user string, key []byte) error {
	ctx, cancel := context.WithTimeout(ctx, soundStart)
	defer cancel()
	out, noise := boundedBuffer{max: 4 << 10}, boundedBuffer{max: 64 << 10}
	res, err := be.Exec(ctx, container, backend.ExecOptions{
		Cmd:  []string{"/bin/sh", "-c", soundScript, soundPortProgram, strconv.Itoa(soundPort), soundProgram, images.SoundConfig},
		User: user, Stdin: bytes.NewReader(key), Stdout: &out, Stderr: &noise,
		Timeout: soundStart, // a start that the node gives up ends in the den too. The port has its own session, so it stays.
	})
	if err == nil && res.TimedOut {
		err = context.DeadlineExceeded
	}
	if err != nil {
		return fmt.Errorf("start the sound port: %w", err)
	}
	switch answer := strings.TrimSpace(out.buf.String()); answer {
	case "ok":
		return nil
	case "none":
		return ErrNoSoundServer
	case "busy":
		return ErrSoundPortBusy
	default:
		return fmt.Errorf("start the sound port: %.200q", answer)
	}
}

// boundedBuffer fails above max bytes. So the node stops reading an exec whose program writes without an end.
type boundedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		return 0, fmt.Errorf("the program wrote more than %d KiB", b.max>>10)
	}
	return b.buf.Write(p)
}

// dialSound connects to the sound port of a den and sends words to it. Each side proves that it has the key, and the key
// stays secret: another program can have the port, and on some computers the address of the den leads to another one.
func dialSound(ctx context.Context, be backend.Backend, container string, key []byte, words string, limit time.Duration) (*soundConn, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	conn, err := be.Dial(ctx, container, soundPort)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	err = proveSound(conn, key, words)
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("sound port: %w", err)
	}
	return &soundConn{Conn: conn, r: bufio.NewReaderSize(conn, 4096)}, nil
}

func proveSound(conn net.Conn, key []byte, words string) error {
	all := make([]byte, 64, 96) // the random bytes of the den, then of the node, and the words
	if _, err := io.ReadFull(conn, all[:32]); err != nil {
		return err
	}
	_, _ = rand.Read(all[32:])
	all = fmt.Appendf(all, "%-32s", words)
	if _, err := conn.Write(slices.Concat(all[32:], soundProof(key, "node", all))); err != nil {
		return err
	}
	var theirs [sha256.Size]byte
	if _, err := io.ReadFull(conn, theirs[:]); err != nil {
		return err
	}
	if !hmac.Equal(theirs[:], soundProof(key, "den", all)) {
		return errors.New("wrong proof")
	}
	return nil
}

func soundProof(key []byte, side string, all []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(side))
	h.Write(all)
	return h.Sum(nil)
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

// addSound counts one more sound connection of key until end runs, unless there are most.
func (r *Runner) addSound(key portKey, most int) (end func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.soundUse[key] >= most {
		return nil, false
	}
	r.soundUse[key]++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.soundUse[key]--; r.soundUse[key] <= 0 {
			delete(r.soundUse, key)
		}
	}, true
}

// soundConn is the connection to a sound helper, and ends its count. Its portConn closes it once.
// Each write is the sound of a microphone, which is a use of the den.
type soundConn struct {
	net.Conn
	r          *bufio.Reader
	end, touch func()
}

func (c *soundConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *soundConn) Write(p []byte) (int, error) {
	c.touch()
	return c.Conn.Write(p)
}

// CloseWrite is Close: the helper ends when its stdin ends.
func (c *soundConn) CloseWrite() error { return c.Close() }

func (c *soundConn) Close() error {
	c.end()
	return c.Conn.Close()
}
