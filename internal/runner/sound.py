# The sound helper: it runs in a desktop den for one listener and writes the sound of the den to stdout.
# argv: the codec (opus or pcm) and the text of images/desktop/knoll.pa. The first line on stderr is the status:
#   knoll-snd ok <pid> <codec>   frames follow (pcm also when the den has no libopus)
#   knoll-snd none               the den has no sound server
#   knoll-snd err <text>
# A frame is [u8 type][u16 body length][u32 time in ms][payload], big-endian: type 1 is 20 ms of sound, type 2 is a
# heartbeat (each second, no payload). Silence has no frames. The program ends when its stdin ends.
import ctypes as C, fcntl, os, re, struct, subprocess, sys, threading, time

codec, conf = sys.argv[1], sys.argv[2]


def status(text):
    sys.stderr.write("knoll-snd " + text + "\n")
    sys.stderr.flush()


def end(text):
    status(text)
    os._exit(1)


def watch():
    try:
        while os.read(0, 4096):
            pass
    except OSError:
        pass
    os._exit(0)


threading.Thread(target=watch, daemon=True).start()
try:
    os.setpgrp()
except OSError:
    pass  # runc: the exec process already leads its own session

run = os.environ.get("XDG_RUNTIME_DIR") or "/run/user/%d" % os.getuid()
os.environ["XDG_RUNTIME_DIR"] = run
# With a server address, libpulse never starts a server by itself. The latency of the apps is not for this program.
os.environ["PULSE_SERVER"] = "unix:" + run + "/pulse/native"
os.environ.pop("PULSE_LATENCY_MSEC", None)
try:
    os.makedirs(run, 0o700, exist_ok=True)  # a custom image can have none
    # PulseAudio 16 writes errors to the log of the den when a listener with memfd starts while a program plays.
    os.environ["PULSE_CLIENTCONFIG"] = run + "/knoll-client.conf"
    with open(run + "/knoll-client.conf", "w") as f:
        f.write("enable-memfd = no\n")
except OSError as e:
    end("err " + str(e).replace("\n", " ")[:200])


def pactl(*args):
    p = subprocess.run(["pactl", *args], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10)
    return p.returncode == 0, p.stdout.decode("utf-8", "replace")


def prepare():
    """Starts the sound server when none runs, and adds the devices of conf that it does not have."""
    with open(run + "/knoll-sound.lock", "w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        # In a den with the devices in its image, knoll-desktop-init starts the server: at the start of the den, and again
        # after its end.
        limit = time.monotonic() + (5 if os.path.exists("/etc/pulse/knoll.pa") else 0)
        ready = pactl("info")[0]
        while not ready and time.monotonic() < limit:
            time.sleep(0.2)
            ready = pactl("info")[0]
        if not ready:
            with open(run + "/knoll.pa", "w") as f:
                f.write(conf)
            null = subprocess.DEVNULL
            subprocess.Popen(["pulseaudio", "-n", "-F", run + "/knoll.pa", "--daemonize=no", "--exit-idle-time=-1"],
                             stdin=null, stdout=null, stderr=null, start_new_session=True)
            limit = time.monotonic() + 15
            while not pactl("info")[0]:
                if time.monotonic() > limit:
                    end("err the sound server did not start")
                time.sleep(0.1)
        have = {line.split("\t")[1] for kind in ("sinks", "sources") for line in pactl("list", "short", kind)[1].splitlines()}
        added = False
        for line in conf.splitlines():
            name = re.search(r"\b(?:sink|source)_name=(\S+)", line)
            if line.startswith("load-module ") and name and name[1] not in have:
                added = pactl("load-module", *line.split(None, 2)[1:])[0] or added
            elif line.startswith("set-default-") and added:
                pactl(*line.split())


class Spec(C.Structure):
    _fields_ = [("format", C.c_int), ("rate", C.c_uint32), ("channels", C.c_uint8)]


class Attr(C.Structure):
    _fields_ = [(n, C.c_uint32) for n in ("maxlength", "tlength", "prebuf", "minreq", "fragsize")]


try:
    pulse = C.CDLL("libpulse-simple.so.0")
except OSError:
    end("none")
opus = None
if codec == "opus":
    try:
        opus = C.CDLL("libopus.so.0")
    except OSError:
        codec = "pcm"
rate = 48000 if opus else 24000
samples = rate // 50  # 20 ms
size = samples * 4  # stereo, 16 bit
err = C.c_int()
pulse.pa_simple_new.restype = C.c_void_p
pulse.pa_simple_read.argtypes = [C.c_void_p, C.c_void_p, C.c_size_t, C.c_void_p]


def record():
    # PulseAudio keeps at most 500 ms for this program and drops more, so a den without CPU time collects no delay.
    spec, attr, none = Spec(3, rate, 2), Attr(25 * size, none32, none32, none32, size), None
    return pulse.pa_simple_new(none, b"Knoll", 2, b"knoll.monitor", b"Listener", C.byref(spec), none, C.byref(attr), C.byref(err))


none32 = 0xFFFFFFFF
stream = record()
if not stream:
    try:
        prepare()
    except FileNotFoundError:
        end("none")
    except (OSError, subprocess.SubprocessError) as e:
        end("err " + str(e).replace("\n", " ")[:200])
    stream = record()
if not stream:
    pulse.pa_strerror.restype = C.c_char_p
    end("err " + (pulse.pa_strerror(err) or b"no sound").decode("utf-8", "replace").lower())
if opus:
    opus.opus_encoder_create.restype = C.c_void_p
    opus.opus_encode.argtypes = [C.c_void_p, C.c_void_p, C.c_int, C.c_void_p, C.c_int32]
    encoder = opus.opus_encoder_create(48000, 2, 2049, C.byref(err))  # OPUS_APPLICATION_AUDIO
    if not encoder:
        end("err no opus encoder")
    opus.opus_encoder_ctl(C.c_void_p(encoder), 4002, C.c_int(96000))  # OPUS_SET_BITRATE
    opus.opus_encoder_ctl(C.c_void_p(encoder), 4010, C.c_int(5))  # OPUS_SET_COMPLEXITY
    packet = C.create_string_buffer(1276)
status("ok %d %s" % (os.getpid(), codec))
os.dup2(os.open("/dev/null", os.O_WRONLY), 2)


def out(kind, now, payload=b""):
    v = memoryview(struct.pack(">BHI", kind, 4 + len(payload), now & none32) + payload)
    while v:
        try:
            v = v[os.write(1, v):]
        except OSError:
            os._exit(0)


pcm, zero = bytearray(size), bytes(size)
ref = (C.c_char * size).from_buffer(pcm)
count = tail = 0
while pulse.pa_simple_read(stream, ref, size, C.byref(err)) >= 0:
    now = count * 20
    if count % 50 == 0:
        out(2, now)
    count += 1
    # 200 ms of silence follow a sound: the last samples leave the encoder, and a short pause does not end the stream.
    tail = 10 if pcm != zero else tail - 1
    if tail < 0:
        tail = 0
        continue
    if opus:
        n = opus.opus_encode(encoder, ref, samples, packet, len(packet))
        if n > 0:
            out(1, now, packet.raw[:n])
    else:
        out(1, now, bytes(pcm))
os._exit(0)
