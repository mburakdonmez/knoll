"""Types characters outside ASCII on the display of a den (docs/ARCHITECTURE.md, Characters outside ASCII).

xdotool puts a character that the keymap does not have on a spare key code, presses the key and takes the
character off again after some ms. An app that reads the key later gets nothing, or the next character.
This program puts the characters on spare key codes before the first key. xdotool then finds them in the
keymap and presses them like all other keys. The key codes stay until the apps had time to read the keys.

The node puts typekeys_x11.py before this file. Display, Refusal, NO_KEYMAP and name_process are there.

stdin is a JSON object:
  parts  the action in pieces, in order. Each has
    text   the characters outside ASCII, each with the two characters of its key code: without and with Shift
    names  the key names that the keymap may not have, also those of ASCII characters
    keys   the number of keys
    cmd    the xdotool command
    in     the script for "xdotool -", with a "sleep" line for each wait (type_script), or nothing
  keep   the ms from the last use of a key code to the moment when it is free for other characters
  wait   true: end only when the key codes are free, for a secret
The exit code is the one of xdotool, or one of the codes below. stderr then ends with the detail.
"""

import json
import os
import signal
import subprocess
import sys
import time

UNKNOWN_NAME = 42  # 43 is NO_KEYMAP
FEW_KEY_CODES = 44
KEYMAP_CHANGED = 45  # the only one after the first key. The detail is the number of keys that xdotool sent.

# The spare key codes that stay free: the lowest one for another xdotool, the highest ones for the VNC server.
# Both take their key code from that end.
FREE_LOW = 1
FREE_HIGH = 2

# An action with several parts uses its own key codes again. A key code gets another character only when its last
# use is this many ms ago for each key code that this program can use. Fewer key codes than MIN_KEY_CODES would
# make this time too short for a slow app.
MS_PER_KEY_CODE = 25
MIN_KEY_CODES = 10

UNICODE_SYMBOL = 0x1000000  # added to a character above U+00FF, as X11 and xdotool do
# X11 symbols have 29 bits. libX11 gives some larger ones back with another value, so nobody would clear their key code.
MAX_SYMBOL = 0x1FFFFFFF


def now():
    """Milliseconds of a clock that all processes of the den share."""
    return int(time.monotonic() * 1000)


def sleep(seconds):
    time.sleep(seconds)


KEY_END = "\ngetmouselocation\n"  # follows each key of a script and prints one line


def type_script(xdotool, script):
    """Gives xdotool one key at a time. A "sleep" line is the time from the start of a key to the start of the next one.

    So the time of a key is a part of the wait, on each computer.
    """
    start = 0
    for key in script.split(KEY_END)[:-1]:
        if key.startswith("sleep "):
            wait, key = key[len("sleep "):].split("\n", 1)
            time.sleep(max(0, (start or time.monotonic()) + float(wait) - time.monotonic()))
        first, start = not start, time.monotonic()
        xdotool.stdin.write((key + KEY_END).encode())
        xdotool.stdin.flush()
        line = xdotool.stdout.readline()
        if not line:
            return
        os.write(1, line)
        if first:  # xdotool needs time to start
            start = time.monotonic()


def run(command, script):
    """Runs xdotool. Its stdout is the one of this program: the node counts the lines."""
    arguments = [argument.encode() for argument in command]
    if script:
        try:
            with subprocess.Popen(arguments, stdin=subprocess.PIPE, stdout=subprocess.PIPE) as xdotool:
                type_script(xdotool, script)
        except BrokenPipeError:  # xdotool ended: its exit code tells why
            pass
        status = xdotool.returncode
    else:
        status = subprocess.run(arguments, stdin=subprocess.DEVNULL).returncode
    return status if status >= 0 else 128 - status


class Row:
    """A key code of this program: its symbols without and with Shift, the start of the action that used it last, and
    the time of the last use. used is 0 while that action uses it, and also after a cancel of that action."""

    def __init__(self, code, symbols, action, used):
        self.code = code
        self.symbols = symbols
        self.action = action
        self.used = used


class Keymap:
    """The keymap, locked for other X clients. rows has the key codes of this program."""

    def __init__(self, display, action, keep):
        self.display = display
        self.action = action
        self.keep = keep

    def __enter__(self):
        self.display.lock()
        self.symbols = self.display.symbols()
        self.rows = []
        for code, symbols, action, used in self.display.load_rows():
            # Another program can change the keymap, for example setxkbmap. Then the key code is not ours now.
            if self.symbols.get(code, [])[:2] == symbols:
                self.rows.append(Row(code, symbols, action, used))
        return self

    def __exit__(self, *_):
        self.display.save_rows([[row.code, row.symbols, row.action, row.used] for row in self.rows])
        self.display.unlock()

    def put(self, code, symbols):
        self.display.put(code, symbols)
        self.symbols[code] = symbols
        self.rows = [row for row in self.rows if row.code != code]
        if any(symbols):
            self.rows.append(Row(code, symbols, self.action, 0))

    def spare_codes(self):
        spare = [code for code, symbols in sorted(self.symbols.items()) if not any(symbols)]
        return spare[FREE_LOW:max(FREE_LOW, len(spare) - FREE_HIGH)]

    def places(self, symbols, characters):
        """Where the keymap has one of the symbols or characters: {(key code, index): symbol}."""
        return {
            (code, index): symbol
            for code, row in self.symbols.items()
            for index, symbol in enumerate(row)
            if symbol and (symbol in symbols or self.display.character_of(symbol) in characters)
        }

    def free_at(self, row, total):
        """The time from which a key code can get another character."""
        if row.action == self.action:
            return row.used + MS_PER_KEY_CODE * total
        # The other action ended before this one started, also when nobody recorded its last use.
        return (row.used or self.action) + self.keep

    def place(self, needs, several):
        """Puts the needs of a part on key codes. Returns 0, or the ms to wait before the next try.

        An action with several parts first waits for all the key codes of earlier actions: it needs many.
        """
        places = self.places(*wanted(needs))
        symbols = set(places.values())
        characters = {self.display.character_of(symbol) for symbol in symbols}
        missing = {}  # a dict keeps the order
        for symbol, character, pair in needs:
            if symbol not in symbols and character not in characters:
                missing[tuple(pair)] = True

        spare = self.spare_codes()
        total = len(spare) + len(self.rows)
        held = self.display.release(spare + [row.code for row in self.rows])
        spare = [code for code in spare if code not in held]
        found = {code for code, _ in places}
        others = [row for row in self.rows if row.code not in found and row.code not in held]
        if len(missing) > len(spare) + len(others) or several and total < MIN_KEY_CODES:
            raise Refusal(FEW_KEY_CODES)
        others.sort(key=lambda row: self.free_at(row, total))
        again = others[:max(0, len(missing) - len(spare))]
        earlier = [row for row in self.rows if several and row.action != self.action]
        wait = max((self.free_at(row, total) for row in again + earlier), default=0) - now()
        if wait > 0:
            return wait

        for row in self.rows:
            if row.code in found:
                row.action, row.used = self.action, 0
        for pair, code in zip(missing, spare + [row.code for row in again]):
            self.put(code, list(pair))
        return 0


def symbol_of(character):
    number = ord(character)
    return number if number < 0x100 else UNICODE_SYMBOL + number


def wanted(needs):
    """The symbols and the characters of needs."""
    return {symbol for symbol, _, _ in needs}, {character for _, character, _ in needs}


def needs_of(display, part):
    """What the keymap must have for a part: the symbol, its character, and the symbols of the key code that it gets.

    xdotool compares characters for a text, and symbols for a key name, so a name has no character here. The X server
    makes a pair of one Latin-1 letter itself, and xdotool then types a capital letter as a small one. So a key code
    always gets two symbols. A letter gets both cases, so Shift works, but not when only one of them is in ASCII.
    """
    needs = []
    for character, pair in part["text"].items():
        needs.append((symbol_of(character), character, [symbol_of(case) for case in pair]))
    for name in part["names"]:
        symbol = display.symbol_of_name(name)
        if not 0 < symbol <= MAX_SYMBOL:
            raise Refusal(UNKNOWN_NAME, name)
        cases = display.cases_of(symbol)
        same_side = len({display.character_of(case) > "\x7f" for case in cases}) == 1
        needs.append((symbol, None, cases if same_side and symbol in cases else [symbol, symbol]))
    return needs


class Action:
    """The keys of a job. started is its time and its name in the rows."""

    def __init__(self, display, started, job):
        self.display = display
        self.started = started
        self.keep = job["keep"]
        self.parts = job["parts"]
        # An unknown name in the last part must stop the action before the first key.
        self.needs = [needs_of(display, part) for part in self.parts]
        self.wanted = wanted([need for needs in self.needs for need in needs])
        self.sent = 0
        self.places = {}  # where the characters of all parts are, for check

    def keymap(self):
        self.display.use_xtest_keyboard()
        return Keymap(self.display, self.started, self.keep)

    def check(self, keymap):
        """Stops when another program changed a character of the action. The next keys, or an app that reads late, get
        something else."""
        for (code, index), symbol in self.places.items():
            if keymap.symbols.get(code, [])[index:index + 1] != [symbol]:
                raise Refusal(KEYMAP_CHANGED, str(self.sent))

    def prepare(self, needs):
        """Puts the needs of a part in the keymap before its first key."""
        while True:
            with self.keymap() as keymap:
                self.check(keymap)
                wait = keymap.place(needs, len(self.parts) > 1)
                if not wait:
                    # The cleaner of an earlier action can still clear the rows that this one did not take.
                    other = {row.code for row in keymap.rows if row.action != self.started}
                    places = keymap.places(*self.wanted)
                    self.places = {place: symbol for place, symbol in places.items() if place[0] not in other}
                    return
            sleep(wait / 1000)

    def finish(self):
        """Records the last use of the key codes of a part."""
        with self.keymap() as keymap:
            for row in keymap.rows:
                if row.action == self.started and not row.used:
                    row.used = now()
            self.check(keymap)

    def type(self):
        """Returns the exit code of xdotool."""
        for part, needs in zip(self.parts, self.needs):
            try:
                self.prepare(needs)
            except Refusal:
                if self.sent:
                    raise Refusal(KEYMAP_CHANGED, str(self.sent))
                raise
            status = run(part["cmd"], part["in"])
            self.sent += part["keys"]
            if status:
                return status
            self.finish()
        return 0


def free_key_codes(display, action, keep, ended):
    """Clears the key codes of an action that ended, and of earlier ones. A later action clears its own ones."""
    with Keymap(display, action, keep) as keymap:
        for row in list(keymap.rows):
            if row.action <= action and now() - (row.used or ended) >= keep:
                keymap.put(row.code, [0, 0])


class Cleaner:
    """A process that waits until this program ends, for any reason, and frees the key codes after the time keep.

    A cancel or a timeout kills this program, so it cannot do that itself.
    """

    def __init__(self, action, keep):
        reader, self.writer = os.pipe()
        # A signal between fork and SIG_IGN must not stop the cleaner, and it must still stop this program.
        signal.pthread_sigmask(signal.SIG_BLOCK, [signal.SIGTERM])
        self.process = os.fork()
        if self.process == 0:
            try:
                os.close(self.writer)
                self.leave_program()
                os.read(reader, 1)  # returns when this program ends: only it has the other end
                ended = now()
                sleep(keep / 1000)
                free_key_codes(Display(), action, keep, ended)
                os._exit(0)
            finally:
                os._exit(1)
        os.close(reader)
        signal.pthread_sigmask(signal.SIG_UNBLOCK, [signal.SIGTERM])

    @staticmethod
    def leave_program():
        """The node stops the processes of an action, and "timeout" stops its process group."""
        name_process("knoll-keys")
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        signal.pthread_sigmask(signal.SIG_UNBLOCK, [signal.SIGTERM])
        os.setsid()
        # The exec of the node ends when nobody has its streams.
        nowhere = os.open(os.devnull, os.O_RDWR)
        for stream in (0, 1, 2):
            os.dup2(nowhere, stream)

    def wait(self):
        """Ends the action and waits until the key codes are free. Returns 0 when they are."""
        os.close(self.writer)
        _, status = os.waitpid(self.process, 0)
        return status


def type_job(job):
    started = now()
    # The cleaner starts before the X connection opens: it must not hold a connection that locks the X server.
    cleaner = Cleaner(started, job["keep"])
    action = Action(Display(), started, job)
    refusal = None
    try:
        status = action.type()
    except Refusal as error:
        refusal = error
    if job["wait"] and action.sent and cleaner.wait() != 0:
        raise SystemExit("the characters are still in the keymap")
    if refusal:
        raise refusal
    return status


def main():
    try:
        return type_job(json.loads(sys.stdin.buffer.read()))
    except Refusal as refusal:
        sys.stderr.write(str(refusal))
        return refusal.code


if __name__ == "__main__":
    sys.exit(main())
