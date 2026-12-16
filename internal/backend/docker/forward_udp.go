package docker

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
	"sync"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// forwardUDPScript picks the UDP relay program of the image. Only perl and
// python3 can frame datagrams on the exec byte stream. $1 is the port.
const forwardUDPScript = `p=$1
if command -v perl >/dev/null 2>&1; then exec perl -e "$2" "$p"; fi
if command -v python3 >/dev/null 2>&1; then exec python3 -c "$3" "$p"; fi
echo "knoll-fwd norelay" >&2; exit 127`

// forwardUDPPerl relays frames [u16 big-endian length][payload] on stdin
// and stdout to a connected UDP socket.
const forwardUDPPerl = `use strict; use IO::Socket::INET; use IO::Select; use Socket;
my $p = shift; my $s = IO::Socket::INET->new(PeerAddr => "127.0.0.1", PeerPort => $p, Proto => "udp");
if (!$s) { my $e = lc "$!"; print STDERR "knoll-fwd err $e\n"; exit 2; }
setpgrp(0, 0); print STDERR "knoll-fwd ok $$\n"; open(STDERR, ">", "/dev/null");
binmode STDIN; binmode STDOUT; $SIG{PIPE} = "IGNORE";
sub put { my ($fh, $b) = @_; my $o = 0; while ($o < length $b) { my $n = syswrite($fh, $b, length($b) - $o, $o); return 0 unless defined $n; $o += $n; } 1 }
my $sel = IO::Select->new(\*STDIN, $s); my ($six, $last, $in) = (0, undef, "");
sub six { return if $six; $six = 1; return unless eval { require IO::Socket::IP; 1 };
  my $n = IO::Socket::IP->new(PeerHost => "::1", PeerPort => $p, Proto => "udp") or return;
  $sel->remove($s); close $s; $s = $n; $sel->add($s); send($s, $last, 0) if defined $last; }
while (1) {
  for my $fh ($sel->can_read) {
    if (fileno($fh) == fileno(STDIN)) {
      my $n = sysread(STDIN, $in, 65536, length $in); exit 0 unless $n;
      while (length($in) >= 2) { my $l = unpack("n", $in); last if length($in) < 2 + $l;
        $last = substr($in, 2, $l); substr($in, 0, 2 + $l) = "";
        if (!defined send($s, $last, 0) && $!{ECONNREFUSED}) { six(); } }
    } elsif (fileno($fh) == fileno($s)) { # drain: one reply per select drops replies under load
      my ($d, $o) = (undef, "");
      for (1 .. 256) { if (defined recv($s, $d, 65535, MSG_DONTWAIT)) { $o .= pack("n", length $d) . $d; next; }
        six() if $!{ECONNREFUSED}; last; }
      put(\*STDOUT, $o) or exit 0 if length $o;
    }
  }
}`

// forwardUDPPython is forwardUDPPerl for images with python3 and without perl.
const forwardUDPPython = `import os, select, socket, struct, sys
p = int(sys.argv[1])
try:
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.connect(("127.0.0.1", p))
except OSError as e:
    sys.stderr.write("knoll-fwd err %s\n" % (e.strerror or str(e)).lower()); sys.exit(2)
try: os.setpgrp()
except OSError: pass  # runc: the exec process already leads its own session
sys.stderr.write("knoll-fwd ok %d\n" % os.getpid()); sys.stderr.flush()
six = False; last = None; buf = b""
def swap():
    global s, six
    if six: return
    six = True
    try:
        n = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM); n.connect(("::1", p))
    except OSError: return
    s.close(); s = n
    if last is not None:
        try: s.send(last)
        except OSError: pass
def out(b):
    v = memoryview(b)
    while v:
        v = v[os.write(1, v):]
while True:
    r = select.select([0, s], [], [])[0]
    if 0 in r:
        b = os.read(0, 65536)
        if not b: os._exit(0)
        buf += b; i = 0
        while len(buf) - i >= 2:
            n = struct.unpack_from(">H", buf, i)[0]
            if len(buf) - i < 2 + n: break
            last = buf[i + 2:i + 2 + n]; i += 2 + n
            try: s.send(last)
            except ConnectionRefusedError: swap()
            except OSError: pass
        buf = buf[i:]
    if s in r:
        o = []
        for _ in range(256):
            try: d = s.recv(65535, socket.MSG_DONTWAIT)
            except ConnectionRefusedError: swap(); break
            except OSError: break
            o.append(struct.pack(">H", len(d)) + d)
        if o:
            try: out(b"".join(o))
            except OSError: os._exit(0)`

func (b *Backend) ForwardUDP(ctx context.Context, id string, port int) (backend.DatagramConn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid port %d", port)
	}
	cmd := []string{"/bin/sh", "-c", forwardUDPScript, "sh", strconv.Itoa(port), forwardUDPPerl, forwardUDPPython}
	c, err := b.startRelay(ctx, id, port, cmd, fmt.Errorf("%w: UDP needs perl or python3", backend.ErrNoUDPRelay))
	if err != nil {
		return nil, err
	}
	return &udpConn{c: c}, nil
}

// udpConn frames datagrams on the byte stream of a relay process.
type udpConn struct {
	c    *forwardConn
	head [2]byte // read side only

	writeMu sync.Mutex
	wbuf    []byte
}

func (u *udpConn) ReadDatagram(p []byte) (int, error) {
	if _, err := io.ReadFull(&u.c.dm, u.head[:]); err != nil {
		return 0, err
	}
	n := int(binary.BigEndian.Uint16(u.head[:]))
	if n > len(p) {
		return 0, fmt.Errorf("datagram of %d bytes, buffer %d", n, len(p))
	}
	if _, err := io.ReadFull(&u.c.dm, p[:n]); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, err
	}
	return n, nil
}

// WriteDatagram writes header and payload in one Write.
func (u *udpConn) WriteDatagram(p []byte) error {
	if len(p) > backend.MaxDatagram {
		return fmt.Errorf("datagram of %d bytes: the limit is %d", len(p), backend.MaxDatagram)
	}
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	u.wbuf = binary.BigEndian.AppendUint16(u.wbuf[:0], uint16(len(p)))
	u.wbuf = append(u.wbuf, p...)
	_, err := u.c.Write(u.wbuf)
	return err
}

func (u *udpConn) Close() error { return u.c.Close() }
