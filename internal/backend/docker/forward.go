package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// forwardScript picks the first relay program of the image (see docs/ports.md). $1 is the port.
const forwardScript = `p=$1
if command -v perl >/dev/null 2>&1; then exec perl -e "$2" "$p"; fi
if command -v python3 >/dev/null 2>&1; then exec python3 -c "$3" "$p"; fi
if command -v socat >/dev/null 2>&1; then echo "knoll-fwd ok $$" >&2; exec socat - "TCP:127.0.0.1:$p" 2>/dev/null; fi
if command -v nc >/dev/null 2>&1; then echo "knoll-fwd ok $$" >&2; exec nc 127.0.0.1 "$p" 2>/dev/null; fi
if command -v bash >/dev/null 2>&1; then
  exec bash -c 'exec 3<>"/dev/tcp/127.0.0.1/$1" || { echo "knoll-fwd err connection refused" >&2; exit 2; }
trap "kill \$up \$down 2>/dev/null; wait; exit 0" TERM
echo "knoll-fwd ok $$" >&2; exec 2>/dev/null; cat <&0 >&3 & up=$!; cat <&3 & down=$!
wait $down; kill $up 2>/dev/null; wait' bash "$p"
fi
echo "knoll-fwd norelay" >&2; exit 127`

// forwardPerl is the relay of images with perl (perl-base is essential in Debian and Ubuntu).
const forwardPerl = `use strict; use IO::Socket::INET; use Socket;
my $p = shift; my $s = IO::Socket::INET->new(PeerAddr => "127.0.0.1", PeerPort => $p, Proto => "tcp");
my $err = "$!";
if (!$s && eval { require IO::Socket::IP; 1 }) { $s = IO::Socket::IP->new(PeerHost => "::1", PeerPort => $p, Proto => "tcp"); }
if (!$s) { $err = lc $err; print STDERR "knoll-fwd err $err\n"; exit 2; }
setpgrp(0, 0); print STDERR "knoll-fwd ok $$\n"; open(STDERR, ">", "/dev/null");
binmode STDIN; binmode STDOUT; binmode $s; $SIG{PIPE} = "IGNORE";
sub put { my ($fh, $b) = @_; my $o = 0; while ($o < length $b) { my $n = syswrite($fh, $b, length($b) - $o, $o); return 0 unless defined $n; $o += $n; } 1 }
my $kid; sub quit { if ($kid) { kill "TERM", $kid; waitpid($kid, 0); } exit 0; } $SIG{TERM} = \&quit;
$kid = fork(); exit 1 unless defined $kid;
if ($kid == 0) { close STDOUT; my $b; while (1) { my $n = sysread(STDIN, $b, 65536); last unless $n; put($s, $b) or last; } shutdown($s, 1); exit 0; }
close STDIN; my $b; while (1) { my $n = sysread($s, $b, 65536); last unless $n; put(\*STDOUT, $b) or last; }
quit();`

// forwardPython is the relay of images with python3 and without perl.
const forwardPython = `import os, socket, sys, threading
p = int(sys.argv[1]); s = None; err = "connection refused"
for fam, host in ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET6, "::1")):
    try:
        s = socket.socket(fam, socket.SOCK_STREAM); s.connect((host, p)); break
    except OSError as e:
        err = (e.strerror or str(e)).lower(); s = None
if s is None:
    sys.stderr.write("knoll-fwd err %s\n" % err); sys.exit(2)
sys.stderr.write("knoll-fwd ok %d\n" % os.getpid()); sys.stderr.flush()
def up():
    while True:
        b = os.read(0, 65536)
        if not b: break
        try: s.sendall(b)
        except OSError: break
    try: s.shutdown(socket.SHUT_WR)
    except OSError: pass
threading.Thread(target=up, daemon=True).start()
while True:
    try: b = s.recv(65536)
    except OSError: break
    if not b: break
    v = memoryview(b)
    while v:
        try: n = os.write(1, v)
        except OSError: os._exit(0)
        v = v[n:]
os._exit(0)`

// forwardKill ends a relay and its child when the node closed first.
const forwardKill = `kill -TERM -- "-$1" 2>/dev/null || kill -TERM "$1" 2>/dev/null; exit 0`

// forwardHandshake is the time limit from the first engine call to the status line. A variable for the tests.
var forwardHandshake = 30 * time.Second

// errEnded: a program ended before its status line.
var errEnded = errors.New("the program ended before its status")

// maxEarly is the limit of the stdout bytes before the status line. stdout can overtake stderr, but only by some reads.
const maxEarly = 256 << 10

// maxNoise is the limit of all stderr bytes of a program. The programs of Knoll write only some lines there.
const maxNoise = 64 << 10

func (b *Backend) Forward(ctx context.Context, id string, port int) (backend.Conn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid port %d", port)
	}
	cmd := []string{"/bin/sh", "-c", forwardScript, "sh", strconv.Itoa(port), forwardPerl, forwardPython}
	c, err := b.startRelay(ctx, id, port, cmd, fmt.Errorf("%w: it needs perl, python3, socat, nc or bash", backend.ErrNoRelay))
	if err != nil {
		return nil, err
	}
	return c, nil
}

// startRelay runs a relay program in the container and waits for its status
// line. noRelay is the error of the "norelay" answer.
func (b *Backend) startRelay(ctx context.Context, id string, port int, cmd []string, noRelay error) (*forwardConn, error) {
	return b.startRelayTo(ctx, id, "port "+strconv.Itoa(port), "den:"+strconv.Itoa(port), cmd, noRelay)
}

// startRelayTo is startRelay for any target. what names the target in
// errors, remote is the RemoteAddr of the connection.
func (b *Backend) startRelayTo(ctx context.Context, id, what, remote string, cmd []string, noRelay error) (*forwardConn, error) {
	c, status, err := b.execRelay(ctx, id, what, remote, "knoll-fwd ", cmd)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(status, "ok "):
		c.pid, _ = strconv.Atoi(strings.TrimPrefix(status, "ok "))
		return c, nil
	case status == "norelay":
		c.hj.Close()
		return nil, noRelay
	case strings.HasPrefix(status, "err "):
		c.hj.Close()
		return nil, fmt.Errorf("%w: %s: %s", backend.ErrRefused, what, strings.TrimPrefix(status, "err "))
	}
	c.hj.Close()
	return nil, fmt.Errorf("%s relay: unexpected answer %q", what, status)
}

// execRelay starts a program in the container as root and reads its status
// line: the first stderr line that starts with prefix. It returns the line
// without the prefix.
func (b *Backend) execRelay(ctx context.Context, id, what, remote, prefix string, cmd []string) (*forwardConn, string, error) {
	start, cancel := context.WithTimeoutCause(ctx, forwardHandshake, fmt.Errorf("%s relay: no answer in %s", what, forwardHandshake))
	defer cancel()
	return b.execStatus(start, id, what+" relay", remote, prefix, client.ExecCreateOptions{User: "0", Cmd: cmd})
}

// execStatus is execRelay with the user, the folder and the environment of opts. The exec has no TTY. start limits the
// time until the status line.
func (b *Backend) execStatus(start context.Context, id, what, remote, prefix string, opts client.ExecCreateOptions) (*forwardConn, string, error) {
	opts.AttachStdin, opts.AttachStdout, opts.AttachStderr = true, true, true
	cr, err := b.cli.ExecCreate(start, id, opts)
	if start.Err() != nil {
		return nil, "", context.Cause(start)
	}
	if err != nil {
		return nil, "", mapErr(err)
	}
	att, err := b.cli.ExecAttach(start, cr.ID, client.ExecAttachOptions{})
	if err != nil {
		if start.Err() != nil {
			return nil, "", context.Cause(start)
		}
		return nil, "", mapErr(err)
	}
	c := &forwardConn{b: b, container: id, remote: remote, hj: att.HijackedResponse}
	c.dm.r = att.Reader
	stop := context.AfterFunc(start, func() { _ = att.Conn.SetReadDeadline(time.Unix(1, 0)) })
	status, err := c.dm.status(prefix)
	if !stop() {
		// A relay ends when its stdin ends, also when the engine starts it later.
		att.Close()
		return nil, "", context.Cause(start)
	}
	if err != nil {
		att.Close()
		return nil, "", fmt.Errorf("%s: %w", what, err)
	}
	return c, status, nil
}

// forwardConn is the exec stream of one relay process.
type forwardConn struct {
	b         *Backend
	container string
	remote    string // RemoteAddr
	pid       int
	hj        client.HijackedResponse
	dm        demux

	writeMu   sync.Mutex
	closeOnce sync.Once
}

func (c *forwardConn) Read(p []byte) (int, error) { return c.dm.Read(p) }

func (c *forwardConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.hj.Conn.Write(p)
}

func (c *forwardConn) CloseWrite() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.hj.CloseWrite()
}

// Close ends the stream and kills a relay that is still running, so the
// port side sees the close too.
func (c *forwardConn) Close() error {
	c.closeOnce.Do(func() {
		c.hj.Close()
		if c.dm.ended() || c.pid <= 1 {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, _ = c.b.Exec(ctx, c.container, backend.ExecOptions{
				Cmd: []string{"/bin/sh", "-c", forwardKill, "sh", strconv.Itoa(c.pid)}, User: "0",
			})
		}()
	})
	return nil
}

func (c *forwardConn) LocalAddr() net.Addr  { return forwardAddr("knoll-node") }
func (c *forwardConn) RemoteAddr() net.Addr { return forwardAddr(c.remote) }

func (c *forwardConn) SetDeadline(t time.Time) error      { return c.hj.Conn.SetDeadline(t) }
func (c *forwardConn) SetReadDeadline(t time.Time) error  { return c.hj.Conn.SetReadDeadline(t) }
func (c *forwardConn) SetWriteDeadline(t time.Time) error { return c.hj.Conn.SetWriteDeadline(t) }

type forwardAddr string

func (a forwardAddr) Network() string { return "knoll" }
func (a forwardAddr) String() string  { return string(a) }

// demux reads the stdout frames of a multiplexed exec stream (header: stream
// byte, 3 zero bytes, big-endian length).
type demux struct {
	r       *bufio.Reader
	left    int    // stdout bytes left in the current frame
	pending []byte // stdout bytes that came before the status line
	stderr  []byte
	noise   int // stderr bytes so far, frame headers included

	mu  sync.Mutex
	eof bool

	read   int64 // stdout bytes Read returned
	half   bool  // the relay wrote "knoll-fwd eof <n>": stdout ends after halfAt bytes
	halfAt int64
}

// relayEOF on stderr ("knoll-fwd eof <stdout bytes>") ends stdout while the relay still copies the
// other way (half-close). An exec stream cannot end stdout alone, and stderr can overtake stdout.
const relayEOF = "knoll-fwd eof "

// status reads frames until the relay's status line on stderr: the first
// line that starts with prefix.
func (d *demux) status(prefix string) (string, error) {
	var other strings.Builder // the lines before it. count limits them
	for {
		if i := bytes.IndexByte(d.stderr, '\n'); i >= 0 {
			line := strings.TrimSpace(string(d.stderr[:i]))
			d.stderr = d.stderr[i+1:]
			if s, ok := strings.CutPrefix(line, prefix); ok {
				d.stderr = nil
				return s, nil
			}
			other.WriteString(line + "\n")
			continue
		}
		stream, n, err := d.header()
		if err != nil {
			// An engine writes the reason of a failed start to stdout or stderr.
			if text := strings.TrimSpace(other.String() + string(d.stderr) + string(d.pending)); text != "" {
				return "", fmt.Errorf("%w: %s", errEnded, model.Quoted(text, 200))
			}
			if errors.Is(err, io.EOF) {
				err = errEnded
			}
			return "", err
		}
		if stream == 1 && len(d.pending)+n > maxEarly {
			return "", errors.New("the program sent data before its status")
		}
		if stream != 1 {
			if err := d.count(n); err != nil {
				return "", err
			}
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(d.r, buf); err != nil {
			return "", err
		}
		switch stream {
		case 1:
			d.pending = append(d.pending, buf...)
		case 2:
			if len(d.stderr) < 4096 {
				d.stderr = append(d.stderr, buf...)
			}
		}
	}
}

// count adds a stderr frame of n bytes to the noise, and fails above the limit.
func (d *demux) count(n int) error {
	if d.noise += 8 + n; d.noise > maxNoise {
		return errors.New("the program wrote too much to stderr")
	}
	return nil
}

func (d *demux) header() (stream byte, n int, err error) {
	var h [8]byte
	if _, err := io.ReadFull(d.r, h[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			err = io.EOF
		}
		return 0, 0, err
	}
	return h[0], int(binary.BigEndian.Uint32(h[4:])), nil
}

func (d *demux) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(d.pending) > 0 {
		n := copy(p, d.pending)
		d.pending = d.pending[n:]
		d.read += int64(n)
		return n, nil
	}
	for d.left == 0 {
		if d.half && d.read >= d.halfAt {
			return 0, io.EOF
		}
		stream, n, err := d.header()
		if err != nil {
			if errors.Is(err, io.EOF) {
				d.mu.Lock()
				d.eof = true
				d.mu.Unlock()
			}
			return 0, err
		}
		if stream == 1 {
			d.left = n
			continue
		}
		if err := d.count(n); err != nil {
			return 0, err
		}
		if n > 64 {
			if _, err := d.r.Discard(n); err != nil {
				return 0, err
			}
			continue
		}
		var buf [64]byte
		if _, err := io.ReadFull(d.r, buf[:n]); err != nil {
			return 0, err
		}
		if s, ok := strings.CutPrefix(strings.TrimSpace(string(buf[:n])), relayEOF); ok && stream == 2 {
			if at, err := strconv.ParseInt(s, 10, 64); err == nil {
				d.half, d.halfAt = true, at
			}
		}
	}
	if len(p) > d.left {
		p = p[:d.left]
	}
	n, err := d.r.Read(p)
	d.left -= n
	d.read += int64(n)
	if errors.Is(err, io.EOF) && d.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// ended reports whether the relay closed the stream (the process is gone).
func (d *demux) ended() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.eof
}
