# The sound port: it runs in a desktop den and gives the node a connection to sound.py, so no exec of the engine stays open.
# argv: the TCP port, the text of sound.py and the text of images/desktop/knoll.pa. stdin: the key, 32 random bytes.
# It leaves the exec at once and ends 60 s after its last helper. stdout, before that, is one line:
#   ok           the port is open
#   busy         another program has the port
#   err <text>
# A connection: the server sends 32 random bytes. The node answers with 96 bytes: 32 random bytes of its own, the words for
# sound.py (the codec and the mode, with spaces up to 32 bytes), and the HMAC-SHA256 of "node", the bytes of the server and
# these 64. The server sends the HMAC of "den" and the same, and then the socket is the stdin and the stdout of sound.py. So
# the key never goes over the network, each side knows the other one, and nobody on the way can change the words.
import errno, fcntl, hashlib, hmac, os, selectors, signal, socket, sys, time

IDLE = 60  # seconds without a helper before the end
WAIT = 5  # seconds for the proof of a connection
MOST = 32  # connections without a proof. A new one ends the oldest one.

port, helper, conf = int(sys.argv[1]), sys.argv[2], sys.argv[3]


def end(text):
    os.write(1, (text + "\n").encode())
    os._exit(0)


def proof(side, ours, theirs):
    return hmac.new(key, side + ours + theirs, hashlib.sha256).digest()


def take(lock):
    """Waits for the lock. A server that has it lost its node: only a node without a working server starts one."""
    limit, told = time.monotonic() + 5, 0
    while True:
        try:
            return fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            if time.monotonic() > limit:
                end("busy")
        text = os.pread(lock, 16, 0)
        pid = int(text) if text.isdigit() else 0
        if pid > 1 and pid != told:
            told = pid
            try:
                os.kill(pid, signal.SIGTERM)
            except ProcessLookupError:
                pass
        time.sleep(0.05)


def listen():
    limit = time.monotonic() + 1
    while True:
        s = socket.socket()
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        try:
            s.bind(("", port))
            s.listen(16)
            return s
        except OSError as e:
            if e.errno != errno.EADDRINUSE:
                raise
        s.close()
        if time.monotonic() > limit:
            end("busy")
        time.sleep(0.1)


def serve(s, words):
    """Runs sound.py with the socket s, in a child. words are its arguments."""
    for other in (server, sel, *waiting):
        other.close()
    os.close(lock)
    s.setblocking(True)
    s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    # Less old sound waits for a node that stopped for a moment. A node that is gone ends the helper.
    s.setsockopt(socket.SOL_SOCKET, socket.SO_SNDBUF, 64 << 10)
    s.setsockopt(socket.IPPROTO_TCP, socket.TCP_USER_TIMEOUT, 30000)
    os.dup2(s.fileno(), 0)
    os.dup2(s.fileno(), 1)
    s.close()
    sys.argv = ["sound.py", words[0], conf, *words[1:]]
    exec(program, {"__name__": "__main__"})


def drop(s):
    sel.unregister(s)
    del waiting[s]
    s.close()


key = b""
while len(key) < 32:
    part = os.read(0, 32 - len(key))
    if not part:
        os._exit(1)
    key += part
run = os.environ.get("XDG_RUNTIME_DIR") or "/run/user/%d" % os.getuid()
try:
    os.closerange(3, 256)
    left, leave = os.pipe()
    if os.fork():
        os.close(leave)
        os.read(left, 1)  # until the child left the exec, or ended
        os._exit(0)
    os.close(left)
    os.setsid()
    os.chdir("/")
    null = os.open("/dev/null", os.O_RDWR)
    os.makedirs(run, 0o700, exist_ok=True)  # a custom image can have none
    lock = os.open(run + "/knoll-sound.pid", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    take(lock)
    os.ftruncate(lock, 0)
    server = listen()
    os.pwrite(lock, b"%d" % os.getpid(), 0)
    program = compile(helper, "sound.py", "exec")
    server.setblocking(False)
    sel = selectors.DefaultSelector()
    sel.register(server, selectors.EVENT_READ)
except OSError as e:
    end("err " + str(e).replace("\n", " ")[:200])
os.write(1, b"ok\n")  # the last step that the node can see: nothing after it can fail
for fd in range(3):
    os.dup2(null, fd)
os.close(null)
os.close(leave)
waiting = {}  # a connection without a proof -> [our random bytes, its bytes so far, its time limit]
helpers, used = 0, time.monotonic()
while True:
    now = time.monotonic()
    while helpers and os.waitpid(-1, os.WNOHANG)[0]:
        helpers -= 1
        used = now
    if not helpers and now - used > IDLE:
        os._exit(0)
    for s in [s for s, (_, _, limit) in waiting.items() if limit < now]:
        drop(s)
    for event, _ in sel.select(1):
        s = event.fileobj
        try:
            if s is server:
                s = server.accept()[0]
                s.setblocking(False)
                if len(waiting) >= MOST:
                    drop(next(iter(waiting)))
                waiting[s] = [os.urandom(32), b"", now + WAIT]
                sel.register(s, selectors.EVENT_READ)
                s.send(waiting[s][0])
                continue
            if s not in waiting:
                continue
            ours, got, _ = waiting[s]
            part = s.recv(96 - len(got))  # nothing after the proof
            got += part
            waiting[s][1] = got
            if part and len(got) < 96:
                continue
            if len(got) == 96 and hmac.compare_digest(proof(b"node", ours, got[:64]), got[64:]):
                s.send(proof(b"den", ours, got[:64]))
                try:
                    child = os.fork()
                except OSError:  # too many processes in the den
                    child = -1
                if child == 0:
                    try:
                        waiting.pop(s)
                        serve(s, got[32:64].decode("ascii").split())
                    finally:
                        os._exit(1)
                helpers += child > 0
            drop(s)
        except BlockingIOError:
            pass
        except OSError:
            if s in waiting:
                drop(s)
