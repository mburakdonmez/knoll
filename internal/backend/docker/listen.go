package docker

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// listenScript picks the listener of den entrances. argv: bind, port, tcp|udp, handoff folder (else /tmp/knoll-lsn-<id>).
// stderr: "knoll-lsn ok <pid> <folder used, "-" for UDP>" | "knoll-lsn err <text>" | "knoll-lsn norelay".
// TCP stdout: "a <n> <peer host> <peer port>\n" once <folder>/<n> accepts (30 s, then the TCP conn closes).
// UDP frames [u8 type][u32 flow][u16 len][payload]: out 1 open ("<host> <port>"), 2 data; in 2 data, 3 forget.
const listenScript = `if command -v perl >/dev/null 2>&1; then exec perl -e "$5" "$1" "$2" "$3" "$4"; fi
if command -v python3 >/dev/null 2>&1; then exec python3 -c "$6" "$1" "$2" "$3" "$4"; fi
echo "knoll-lsn norelay" >&2; exit 127`

// listenPerl is the listener of images with perl.
const listenPerl = `use strict; use Socket qw(:DEFAULT :addrinfo); use IO::Select; use IO::Socket::INET; use IO::Socket::UNIX; use POSIX ();
my ($bind, $port, $proto, $want) = @ARGV; my $tcp = $proto eq "tcp";
umask 077; $SIG{PIPE} = "IGNORE";
my %o = (LocalHost => $bind, LocalPort => $port, Proto => $proto);
if ($tcp) { $o{Listen} = 128; $o{ReuseAddr} = 1; }
my $l = (eval { require IO::Socket::IP; 1 }) ? IO::Socket::IP->new(%o) : IO::Socket::INET->new(%o);
if (!$l) { my $e = $!{EADDRINUSE} ? "address already in use" : lc("$!" || "$@"); print STDERR "knoll-lsn err $e\n"; exit 2; }
my $dir = "-";
if ($tcp) {
  (my $id = $want) =~ s{.*/}{};
  my $mk = sub { my $d = shift; (my $up = $d) =~ s{/[^/]*$}{}; mkdir $up, 0700 if length $up && !-d $up;
    if (-l $d || (-e $d && !-d $d)) { unlink $d; } elsif (-d $d) { unlink glob("$d/*"); rmdir $d; }
    return mkdir($d, 0700) ? $d : undef; };
  $dir = $mk->($want) // $mk->("/tmp/knoll-lsn-$id");
  if (!defined $dir) { my $e = lc "$!"; print STDERR "knoll-lsn err handoff folder: $e\n"; exit 2; }
}
setpgrp(0, 0); print STDERR "knoll-lsn ok $$ $dir\n"; open(STDERR, ">", "/dev/null");
binmode STDIN; binmode STDOUT;
sub put { my ($fh, $b) = @_; my $o = 0; while ($o < length $b) { my $n = syswrite($fh, $b, length($b) - $o, $o); return 0 unless defined $n; $o += $n; } 1 }
sub done { $SIG{TERM} = "IGNORE"; my $group = getpgrp() == $$; kill "TERM", -$$ if $group;
  if ($tcp) { unlink glob("$dir/*"); rmdir $dir;
    if ($group) { $SIG{CHLD} = "DEFAULT"; 1 while waitpid(-1, 0) > 0; } } # PID 1 may not reap orphans
  POSIX::_exit(0); }
$SIG{TERM} = \&done;
sub hand { my ($c, $n) = @_; my $p = "$dir/$n";
  my $u = IO::Socket::UNIX->new(Type => SOCK_STREAM, Local => $p, Listen => 1) or POSIX::_exit(1);
  chmod 0600, $p;
  put(\*STDOUT, "a $n " . $c->peerhost . " " . $c->peerport . "\n") or POSIX::_exit(0);
  my $k; $k = $u->accept if IO::Select->new($u)->can_read(30);
  unlink $p; close $u;
  if (!$k) { close $c; POSIX::_exit(0); }
  # One copier for each direction: a select loop with blocking writes deadlocks when both ways fill up.
  my $kid; $SIG{TERM} = sub { if ($kid) { kill "TERM", $kid; waitpid($kid, 0); } POSIX::_exit(0); };
  $kid = fork(); POSIX::_exit(1) unless defined $kid;
  if ($kid == 0) { my $b; while (1) { my $r = sysread($c, $b, 65536); last unless $r; put($k, $b) or last; } shutdown($k, 1); POSIX::_exit(0); }
  my $b; while (1) { my $r = sysread($k, $b, 65536); last unless $r; put($c, $b) or last; } shutdown($c, 1);
  waitpid($kid, 0); POSIX::_exit(0); }
my $sel = IO::Select->new(\*STDIN, $l);
if ($tcp) {
  $SIG{CHLD} = "IGNORE"; my $n = 0;
  while (1) { for my $fh ($sel->can_read) {
    if (fileno($fh) == fileno(STDIN)) { my $b; done() unless sysread(STDIN, $b, 65536); next; }
    my $c = $l->accept or next; $n++;
    my $kid = fork();
    if (!defined $kid || $kid) { close $c; next; }
    $SIG{TERM} = "DEFAULT"; $SIG{CHLD} = "DEFAULT"; close $l; close STDIN; hand($c, $n);
  } }
}
my ($in, $next, %flow, %addr) = ("", 0);
while (1) { for my $fh ($sel->can_read) {
  if (fileno($fh) == fileno(STDIN)) {
    done() unless sysread(STDIN, $in, 65536, length $in);
    while (length($in) >= 7) { my ($t, $f, $len) = unpack("CNn", $in); last if length($in) < 7 + $len;
      my $d = substr($in, 7, $len); substr($in, 0, 7 + $len) = "";
      next unless exists $addr{$f};
      if ($t == 2) { send($l, $d, 0, $addr{$f}); } elsif ($t == 3) { delete $flow{delete $addr{$f}}; } }
  } else { # drain: one datagram per select loses data under load
    my $o = "";
    for (1 .. 256) { my $d; my $a = recv($l, $d, 65535, MSG_DONTWAIT); last unless defined $a;
      my $f = $flow{$a};
      if (!defined $f) { $f = ++$next; $flow{$a} = $f; $addr{$f} = $a;
        my ($err, $h, $sv) = getnameinfo($a, NI_NUMERICHOST | NI_NUMERICSERV); my $id = "$h $sv";
        $o .= pack("CNn", 1, $f, length $id) . $id; }
      $o .= pack("CNn", 2, $f, length $d) . $d; }
    put(\*STDOUT, $o) or done() if length $o;
  }
} }`

// listenPython is listenPerl for images with python3 and without perl.
const listenPython = `import errno, os, select, signal, socket, struct, sys, threading
bind, port, proto, want = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4]
tcp = proto == "tcp"
os.umask(0o077)
try:
    l = socket.socket(socket.AF_INET6 if ":" in bind else socket.AF_INET, socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM)
    if tcp: l.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    l.bind((bind, port))
    if tcp: l.listen(128)
except OSError as e:
    m = "address already in use" if e.errno == errno.EADDRINUSE else (e.strerror or str(e)).lower()  # musl says "address in use"
    sys.stderr.write("knoll-lsn err %s\n" % m); sys.exit(2)
def mk(d):
    try: os.mkdir(os.path.dirname(d), 0o700)
    except OSError: pass
    try:
        if os.path.islink(d) or (os.path.exists(d) and not os.path.isdir(d)): os.unlink(d)
        elif os.path.isdir(d):
            for f in os.listdir(d): os.unlink(os.path.join(d, f))
            os.rmdir(d)
    except OSError: pass
    try: os.mkdir(d, 0o700); return d
    except OSError: return None
d = "-"
if tcp:
    d = mk(want) or mk("/tmp/knoll-lsn-" + os.path.basename(want))
    if d is None:
        sys.stderr.write("knoll-lsn err handoff folder: cannot make it\n"); sys.exit(2)
try: os.setpgrp()
except OSError: pass  # runc: the exec process already leads its own session
sys.stderr.write("knoll-lsn ok %d %s\n" % (os.getpid(), d)); sys.stderr.flush()
os.dup2(os.open("/dev/null", os.O_WRONLY), 2)
def done(*_):
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    group = os.getpgrp() == os.getpid()
    if group:
        try: os.killpg(os.getpid(), signal.SIGTERM)
        except OSError: pass
    if tcp:
        try:
            for f in os.listdir(d): os.unlink(os.path.join(d, f))
            os.rmdir(d)
        except OSError: pass
        if group:  # PID 1 may not reap orphans
            signal.signal(signal.SIGCHLD, signal.SIG_DFL)
            try:
                while True: os.wait()
            except OSError: pass
    os._exit(0)
signal.signal(signal.SIGTERM, done)
def out(b):
    v = memoryview(b)
    while v:
        v = v[os.write(1, v):]
def hand(c, a, n):
    p = os.path.join(d, str(n))
    try:
        u = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM); u.bind(p); os.chmod(p, 0o600); u.listen(1)
        out(("a %d %s %d\n" % (n, a[0], a[1])).encode())
    except OSError: os._exit(1)
    u.settimeout(30); k = None
    try: k = u.accept()[0]
    except OSError: pass
    try: os.unlink(p)
    except OSError: pass
    u.close()
    if k is None: c.close(); os._exit(0)
    k.settimeout(None)
    def up():  # one copier for each direction: a select loop with blocking writes deadlocks
        while True:
            try: b = c.recv(65536)
            except OSError: b = b""
            if not b: break
            try: k.sendall(b)
            except OSError: break
        try: k.shutdown(socket.SHUT_WR)
        except OSError: pass
    th = threading.Thread(target=up); th.start()
    while True:
        try: b = k.recv(65536)
        except OSError: b = b""
        if not b: break
        try: c.sendall(b)
        except OSError: break
    try: c.shutdown(socket.SHUT_WR)
    except OSError: pass
    th.join(); os._exit(0)
if tcp:
    signal.signal(signal.SIGCHLD, signal.SIG_IGN); n = 0
    while True:
        r = select.select([0, l], [], [])[0]
        if 0 in r and not os.read(0, 65536): done()
        if l in r:
            try: c, a = l.accept()
            except OSError: continue
            n += 1
            try: kid = os.fork()
            except OSError: kid = 1
            if kid == 0:
                signal.signal(signal.SIGTERM, signal.SIG_DFL); signal.signal(signal.SIGCHLD, signal.SIG_DFL)
                l.close(); os.close(0); hand(c, a, n)
            c.close()
flows = {}; addrs = {}; nxt = 0; buf = b""
while True:
    r = select.select([0, l], [], [])[0]
    if 0 in r:
        b = os.read(0, 65536)
        if not b: done()
        buf += b; i = 0
        while len(buf) - i >= 7:
            t, f, n = struct.unpack_from(">BIH", buf, i)
            if len(buf) - i < 7 + n: break
            p = buf[i + 7:i + 7 + n]; i += 7 + n
            if f not in addrs: continue
            if t == 2:
                try: l.sendto(p, addrs[f])
                except OSError: pass
            elif t == 3: flows.pop(addrs.pop(f), None)
        buf = buf[i:]
    if l in r: # drain: one datagram per select loses data under load
        o = []
        for _ in range(256):
            try: dg, a = l.recvfrom(65535, socket.MSG_DONTWAIT)
            except OSError: break
            f = flows.get(a)
            if f is None:
                nxt += 1; f = nxt; flows[a] = f; addrs[f] = a
                h = ("%s %d" % (a[0], a[1])).encode(); o.append(struct.pack(">BIH", 1, f, len(h)) + h)
            o.append(struct.pack(">BIH", 2, f, len(dg)) + dg)
        if o:
            try: out(b"".join(o))
            except OSError: done()`

// forwardUnixScript is forwardScript with a unix socket target. $1 is the path.
const forwardUnixScript = `p=$1
if command -v perl >/dev/null 2>&1; then exec perl -e "$2" "$p"; fi
if command -v python3 >/dev/null 2>&1; then exec python3 -c "$3" "$p"; fi
if command -v socat >/dev/null 2>&1; then echo "knoll-fwd ok $$" >&2; exec socat - "UNIX-CONNECT:$p" 2>/dev/null; fi
echo "knoll-fwd norelay" >&2; exit 127`

// forwardUnixPerl is forwardPerl with a unix socket target. At EOF of the socket it writes the
// relayEOF marker and keeps copying stdin until EOF (half-close).
const forwardUnixPerl = `use strict; use IO::Socket::UNIX; use Socket;
my $p = shift; my $s = IO::Socket::UNIX->new(Type => SOCK_STREAM, Peer => $p);
if (!$s) { my $err = lc "$!"; print STDERR "knoll-fwd err $err\n"; exit 2; }
setpgrp(0, 0); print STDERR "knoll-fwd ok $$\n"; open(my $eo, ">&", \*STDERR); open(STDERR, ">", "/dev/null");
binmode STDIN; binmode STDOUT; binmode $s; $SIG{PIPE} = "IGNORE";
sub put { my ($fh, $b) = @_; my $o = 0; while ($o < length $b) { my $n = syswrite($fh, $b, length($b) - $o, $o); return 0 unless defined $n; $o += $n; } 1 }
my $kid; sub quit { if ($kid) { kill "TERM", $kid; waitpid($kid, 0); } exit 0; } $SIG{TERM} = \&quit;
$kid = fork(); exit 1 unless defined $kid;
if ($kid == 0) { close STDOUT; my $b; while (1) { my $n = sysread(STDIN, $b, 65536); last unless $n; put($s, $b) or last; } shutdown($s, 1); exit 0; }
close STDIN; my ($b, $tot, $n) = ("", 0);
while (1) { $n = sysread($s, $b, 65536); last unless $n; put(\*STDOUT, $b) or last; $tot += $n; }
if (defined $n && $n == 0) { syswrite($eo, "knoll-fwd eof $tot\n"); waitpid($kid, 0); exit 0; }
quit();`

// forwardUnixPython is forwardPython with a unix socket target.
const forwardUnixPython = `import os, socket, sys, threading
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
try: s.connect(sys.argv[1])
except OSError as e:
    sys.stderr.write("knoll-fwd err %s\n" % (e.strerror or str(e)).lower()); sys.exit(2)
sys.stderr.write("knoll-fwd ok %d\n" % os.getpid()); sys.stderr.flush()
def up():
    while True:
        b = os.read(0, 65536)
        if not b: break
        try: s.sendall(b)
        except OSError: break
    try: s.shutdown(socket.SHUT_WR)
    except OSError: pass
th = threading.Thread(target=up, daemon=True); th.start()
tot = 0
while True:
    try: b = s.recv(65536)
    except OSError: os._exit(0)
    if not b: break
    v = memoryview(b)
    while v:
        try: n = os.write(1, v)
        except OSError: os._exit(0)
        v = v[n:]
    tot += len(b)
os.write(2, b"knoll-fwd eof %d\n" % tot)
th.join()
os._exit(0)`

// listenIDRe limits entrance ids to names that are safe in a path.
var listenIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// flowHeader is the size of a UDP listener frame header.
const flowHeader = 7

func (b *Backend) Listen(ctx context.Context, id string, spec backend.ListenSpec) (backend.Listener, error) {
	if !listenIDRe.MatchString(spec.ID) {
		return nil, fmt.Errorf("invalid entrance id %q", spec.ID)
	}
	if spec.Port < 1 || spec.Port > 65535 {
		return nil, fmt.Errorf("invalid port %d", spec.Port)
	}
	proto := spec.Protocol
	if proto == "" {
		proto = "tcp"
	}
	if proto != "tcp" && proto != "udp" {
		return nil, fmt.Errorf("invalid protocol %q", spec.Protocol)
	}
	bind := spec.Bind
	if bind == "" {
		bind = "127.0.0.1"
	}
	if net.ParseIP(bind) == nil {
		return nil, fmt.Errorf("invalid bind address %q", spec.Bind)
	}
	addr := net.JoinHostPort(bind, strconv.Itoa(spec.Port)) + "/" + proto
	cmd := []string{"/bin/sh", "-c", listenScript, "sh", bind, strconv.Itoa(spec.Port), proto,
		"/run/knoll-lsn/" + spec.ID, listenPerl, listenPython}
	c, status, err := b.execRelay(ctx, id, "listener "+addr, "den:"+addr, "knoll-lsn ", "0", cmd)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(status, "ok "):
		f := strings.Fields(status)
		if len(f) == 3 {
			c.pid, _ = strconv.Atoi(f[1])
			l := &listener{c: c, tcp: proto == "tcp", dir: f[2]}
			l.lines = bufio.NewReader(&c.dm)
			return l, nil
		}
	case status == "norelay":
		c.hj.Close()
		return nil, fmt.Errorf("%w: den entrances need perl or python3", backend.ErrNoRelay)
	case status == "err "+backend.ErrAddrInUse.Error():
		c.hj.Close()
		return nil, fmt.Errorf("%w: %s", backend.ErrAddrInUse, addr)
	case strings.HasPrefix(status, "err "):
		c.hj.Close()
		return nil, fmt.Errorf("listen on %s: %s", addr, strings.TrimPrefix(status, "err "))
	}
	_ = c.Close()
	return nil, fmt.Errorf("listener %s: unexpected answer %q", addr, status)
}

func (b *Backend) ForwardUnix(ctx context.Context, id, p string) (backend.Conn, error) {
	if !path.IsAbs(p) || strings.ContainsAny(p, "\x00\n") {
		return nil, fmt.Errorf("invalid socket path %q", p)
	}
	cmd := []string{"/bin/sh", "-c", forwardUnixScript, "sh", p, forwardUnixPerl, forwardUnixPython}
	c, err := b.startRelayTo(ctx, id, "socket "+p, "den:"+p, cmd, fmt.Errorf("%w: it needs perl, python3 or socat", backend.ErrNoRelay))
	if err != nil {
		return nil, err
	}
	return c, nil
}

// listener is the exec stream of one listener program (see listenScript).
type listener struct {
	c     *forwardConn
	tcp   bool
	dir   string
	lines *bufio.Reader // TCP: the "a" lines on stdout

	head    [flowHeader]byte // UDP read side only
	writeMu sync.Mutex
	wbuf    []byte
}

var errListenProto = errors.New("wrong protocol for this listener")

func (l *listener) Accept() (int, string, error) {
	if !l.tcp {
		return 0, "", errListenProto
	}
	line, err := l.lines.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) && line != "" {
			err = io.ErrUnexpectedEOF
		}
		return 0, "", err
	}
	f := strings.Fields(line)
	if len(f) != 4 || f[0] != "a" {
		return 0, "", fmt.Errorf("listener: unexpected line %q", strings.TrimSpace(line))
	}
	n, err := strconv.Atoi(f[1])
	if err != nil || n < 1 {
		return 0, "", fmt.Errorf("listener: unexpected line %q", strings.TrimSpace(line))
	}
	return n, f[2] + " " + f[3], nil
}

func (l *listener) Path(n int) string { return l.dir + "/" + strconv.Itoa(n) }

func (l *listener) ReadFlow() (uint32, []byte, string, error) {
	if l.tcp {
		return 0, nil, "", errListenProto
	}
	if _, err := io.ReadFull(&l.c.dm, l.head[:]); err != nil {
		return 0, nil, "", err
	}
	typ := l.head[0]
	flow := binary.BigEndian.Uint32(l.head[1:5])
	data := make([]byte, binary.BigEndian.Uint16(l.head[5:7]))
	if _, err := io.ReadFull(&l.c.dm, data); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, "", err
	}
	switch typ {
	case backend.FlowOpen:
		return flow, nil, string(data), nil
	case backend.FlowData:
		return flow, data, "", nil
	}
	return 0, nil, "", fmt.Errorf("listener: unexpected frame type %d", typ)
}

// WriteFlow writes header and payload in one Write.
func (l *listener) WriteFlow(flow uint32, typ byte, data []byte) error {
	if l.tcp {
		return errListenProto
	}
	if typ != backend.FlowData && typ != backend.FlowForget {
		return fmt.Errorf("invalid frame type %d", typ)
	}
	if len(data) > backend.MaxDatagram {
		return fmt.Errorf("datagram of %d bytes: the limit is %d", len(data), backend.MaxDatagram)
	}
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	l.wbuf = append(l.wbuf[:0], typ)
	l.wbuf = binary.BigEndian.AppendUint32(l.wbuf, flow)
	l.wbuf = binary.BigEndian.AppendUint16(l.wbuf, uint16(len(data)))
	l.wbuf = append(l.wbuf, data...)
	_, err := l.c.Write(l.wbuf)
	return err
}

// Close ends the stream and kills the program and its children.
func (l *listener) Close() error { return l.c.Close() }
