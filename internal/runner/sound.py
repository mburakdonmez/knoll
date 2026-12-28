# The sound helper: it runs in a desktop den for one connection. stdin and stdout are the connection of the node to
# soundport.py. argv: the codec (opus or pcm), the text of images/desktop/knoll.pa and the mode:
#   speaker      writes the sound of the den to stdout
#   microphone   plays the sound of stdin into knoll_mic, so the programs of the den hear it on "Microphone"
# The first line on stdout is the status:
#   ok <codec>   frames follow (pcm also when the den has no libopus)
#   none         the den has no sound server
#   err <text>
# A frame is [u8 type][u16 body length][u32 time in ms][payload], big-endian: type 1 is 20 ms of sound, type 2 is a
# heartbeat on stdout (each second, no payload). The frames of a microphone have a number in place of the time, and type 3
# on stdout (no payload) says which number came last. Silence of the speaker has no frames. The program ends when its
# stdin ends.
import collections, ctypes as C, fcntl, os, re, struct, subprocess, sys, threading, time

codec, conf, mode = sys.argv[1:4]
frames = collections.deque(maxlen=50)  # the sound that waits for the microphone: when the den stops, the newest second
got = None  # the number of the last frame


def status(text):
    os.write(1, (text + "\n").encode("utf-8", "replace"))


def end(text):
    status(text)
    os._exit(1)


def receive():
    global got
    data = b""
    try:
        while chunk := os.read(0, 65536):
            data += chunk
            while len(data) >= 3 and len(data) >= (size := 3 + (data[1] << 8 | data[2])):
                got = int.from_bytes(data[3:7], "big")
                frames.append(data[7:size])
                data = data[size:]
    except OSError:
        pass
    os._exit(0)


threading.Thread(target=receive, daemon=True).start()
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


def rows(kind):
    return [line.split("\t") for line in pactl("list", "short", kind)[1].splitlines()]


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
        sources = {row[1]: row[0] for row in rows("sources")}
        have = {*sources, *(row[1] for row in rows("sinks"))}
        missing = [line for line in conf.splitlines() if line.startswith("load-module ")
                   and (name := re.search(r"\b(?:sink|source)_name=(\S+)", line)) and name[1] not in have]
        if not missing:
            return
        # A program that records the default source moves to each new default, also a listener that asked for the monitor
        # of the speaker by its name. A listener must never hear the microphone: it goes back at once, and until then
        # "Microphone" is silent, because its first helper waits for this function.
        monitor = sources.get("knoll.monitor")
        listeners = [row[0] for row in rows("source-outputs") if row[1] == monitor]
        if listeners:
            pactl("set-default-source", "knoll.monitor")  # only the last line of conf changes the default
        for line in missing:
            pactl("load-module", *line.split(None, 2)[1:])
        for line in conf.splitlines():
            if line.startswith("set-default-"):
                pactl(*line.split())
        for index in listeners:
            pactl("move-source-output", index, "knoll.monitor")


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
channels = 1 if mode == "microphone" else 2
samples = rate // 50  # 20 ms
size = samples * channels * 2  # 16 bit
err = C.c_int()
pulse.pa_simple_new.restype = C.c_void_p
pulse.pa_simple_read.argtypes = pulse.pa_simple_write.argtypes = [C.c_void_p, C.c_void_p, C.c_size_t, C.c_void_p]


def connect():
    spec, none = Spec(3, rate, channels), None
    if mode == "microphone":
        # 100 ms in PulseAudio, because a den at its CPU limit stops for up to that time. Buffer has the rest.
        way, device, name, attr = 1, b"knoll_mic", b"Microphone", Attr(none32, 5 * size, none32, size, none32)
    else:
        # PulseAudio keeps at most 500 ms for this program and drops more, so a den without CPU time collects no delay.
        way, device, name, attr = 2, b"knoll.monitor", b"Listener", Attr(25 * size, none32, none32, none32, size)
    return pulse.pa_simple_new(none, b"Knoll", way, device, name, C.byref(spec), none, C.byref(attr), C.byref(err))


none32 = 0xFFFFFFFF
stream = connect()
if not stream:
    try:
        prepare()
    except FileNotFoundError:
        end("none")
    except (OSError, subprocess.SubprocessError) as e:
        end("err " + str(e).replace("\n", " ")[:200])
    stream = connect()
if not stream:
    pulse.pa_strerror.restype = C.c_char_p
    end("err " + (pulse.pa_strerror(err) or b"no sound").decode("utf-8", "replace").lower())


def out(kind, now, payload=b""):
    v = memoryview(struct.pack(">BHI", kind, 4 + len(payload), now & none32) + payload)
    while v:
        try:
            v = v[os.write(1, v):]
        except OSError:
            os._exit(0)


def speaker():
    if opus:
        opus.opus_encoder_create.restype = C.c_void_p
        opus.opus_encode.argtypes = [C.c_void_p, C.c_void_p, C.c_int, C.c_void_p, C.c_int32]
        encoder = opus.opus_encoder_create(48000, 2, 2049, C.byref(err))  # OPUS_APPLICATION_AUDIO
        if not encoder:
            end("err no opus encoder")
        opus.opus_encoder_ctl(C.c_void_p(encoder), 4002, C.c_int(96000))  # OPUS_SET_BITRATE
        opus.opus_encoder_ctl(C.c_void_p(encoder), 4010, C.c_int(5))  # OPUS_SET_COMPLEXITY
        packet = C.create_string_buffer(1276)
    status("ok " + codec)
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


class Buffer:
    """Says what the microphone plays next. The rules are those of Player in ui/src/lib/speaker.ts: the clock of the den
    can be wrong by more than 1 %, so the speed follows the level of the buffer, and the delay does not grow."""

    TARGET_MIN, TARGET_MAX, TARGET_STEP = 0.08, 0.2, 0.04  # seconds of sound: it starts small and grows after holes
    SLACK = 0.1  # sound above the target plus this is dropped, down to the target
    CALM = 60  # the target shrinks by one step after this time without a hole
    SPEED_MAX, LEVEL_OK, LEVEL_SMOOTH, SPEED_LEVEL, SPEED_LEARN = 0.02, 0.02, 0.04, 0.8, 0.0032

    def __init__(self):
        self.target, self.level, self.learned = self.TARGET_MIN, 0.0, 0.0
        self.playing, self.calm = False, 0.0

    def take(self):
        """The next frame and its speed, or None for 20 ms of silence."""
        clamp = lambda v, most: max(-most, min(most, v))
        level = len(frames) * 0.02
        self.calm += 0.02
        if self.playing and not frames:
            self.playing, self.calm = False, 0.0
            self.target = min(self.TARGET_MAX, self.target + self.TARGET_STEP)
        elif self.calm > self.CALM and self.target > self.TARGET_MIN:
            self.target, self.calm = max(self.TARGET_MIN, self.target - self.TARGET_STEP), 0.0
        if not self.playing:
            if level < self.target - 0.001:
                return None
            self.playing, self.level = True, self.target
        if level > self.target + self.SLACK + 0.001:
            while len(frames) * 0.02 > self.target + 0.001:
                frames.popleft()
            self.level = level = self.target
        self.level += (level - self.level) * self.LEVEL_SMOOTH
        off = self.level - self.target
        wrong = off - clamp(off, self.LEVEL_OK)
        self.learned = clamp(self.learned + wrong * self.SPEED_LEARN, self.SPEED_MAX)
        return frames.popleft(), 1 + clamp(self.learned + wrong * self.SPEED_LEVEL, self.SPEED_MAX)


def microphone():
    if opus:
        opus.opus_decoder_create.restype = C.c_void_p
        opus.opus_decode.argtypes = [C.c_void_p, C.c_char_p, C.c_int32, C.c_void_p, C.c_int, C.c_int]
        decoder = opus.opus_decoder_create(48000, 1, C.byref(err))
        if not decoder:
            end("err no opus decoder")
    try:
        speex = C.CDLL("libspeexdsp.so.1")  # PulseAudio needs it too
        speex.speex_resampler_init.restype = C.c_void_p
        speex.speex_resampler_set_rate_frac.argtypes = [C.c_void_p] + 4 * [C.c_uint32]
        speex.speex_resampler_process_int.argtypes = [C.c_void_p, C.c_uint32] + 4 * [C.c_void_p]
        resampler = speex.speex_resampler_init(1, rate, rate, 3, C.byref(err))
    except OSError:
        resampler = None  # a custom image: the speed stays the same
    buffer, silence = Buffer(), bytes(size)
    # A sink that slept takes up to 2 s for the first sound. The microphone starts after that, so no word is lost.
    for _ in range(4):
        pulse.pa_simple_write(stream, silence, size, C.byref(err))
    status("ok " + codec)
    pcm, played = C.create_string_buffer(size), C.create_string_buffer(size + size // 10)
    count = step = 0
    acked = None
    while True:
        if count % 50 == 0:
            out(2, count * 20)
        count += 1
        # Not in receive(): when PulseAudio hangs, the node must get nothing more.
        if got != acked:
            acked = got
            out(3, acked)
        sound, n = silence, size
        if now := buffer.take():
            frame, speed = now
            if not opus:
                sound = frame
            elif opus.opus_decode(decoder, frame, len(frame), pcm, samples, 0) == samples:
                sound = pcm
            if resampler:
                if round(speed * 10000) != step:
                    step = round(speed * 10000)
                    speex.speex_resampler_set_rate_frac(resampler, step, 10000, rate, rate)
                used, made = C.c_uint32(samples), C.c_uint32(len(played) // 2)
                speex.speex_resampler_process_int(resampler, 0, sound, C.byref(used), played, C.byref(made))
                sound, n = played, 2 * made.value
        # It waits until PulseAudio needs more sound, so the clock of the den sets the pace.
        if pulse.pa_simple_write(stream, sound, n, C.byref(err)) < 0:
            return


microphone() if mode == "microphone" else speaker()
os._exit(0)
