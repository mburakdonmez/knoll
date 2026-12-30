"""A den for tests: an X keymap, xdotool and an app that reads its keys late. It has its own clock and never sleeps.

stdin is one exec as JSON: {"state", "cmd", "stdin", "late", "stopped", "events", "python"}.
stdout is JSON: {"state", "exit", "stdout", "stderr", "typed", "keymap", "clock"}.
All times are ms of the clock of this den. The state goes from one exec to the next.
"""

import json
import sys

# The spare key codes of TigerVNC with the layout "us".
SPARE = [8, 93, 97, 103, 120, 132, 149, 154, 168, 178, 183, 184, 197, 202, 217, 219, 222, 230, 248]
SHIFT_PAIRS = ["aA", "bB", "cC", "dD", "eE", "fF", "gG", "hH", "iI", "jJ", "kK", "lL", "mM", "nN", "oO", "pP", "qQ", "rR",
               "sS", "tT", "uU", "vV", "wW", "xX", "yY", "zZ", "1!", "2@", "3#", "4$", "5%", "6^", "7&", "8*", "9(", "0)",
               "-_", "=+", "[{", "]}", ";:", "'\"", ",<", ".>", "/?", "\\|", "`~", "  "]
NAMED = {"Return": 0xFF0D, "Delete": 0xFFFF, "F13": 0xFFCA, "XF86AudioPlay": 0x1008FF14, "udiaeresis": 0xFC, "Udiaeresis": 0xDC,
         "scedilla": 0x1BA, "KP_Separator": 0xFFAC, "BackSpace": 0xFF08, "Tab": 0xFF09, "Escape": 0xFF1B}
ASCII_NAMES = dict(zip("space exclam quotedbl numbersign dollar percent ampersand apostrophe parenleft parenright asterisk plus comma "
                       "minus period slash".split(), range(0x20, 0x30)))
ASCII_NAMES.update(zip("colon semicolon less equal greater question at".split(), range(0x3A, 0x41)))
ASCII_NAMES.update(zip("bracketleft backslash bracketright asciicircum underscore grave".split(), range(0x5B, 0x61)))
ASCII_NAMES.update(zip("braceleft bar braceright asciitilde".split(), range(0x7B, 0x7F)))
LEGACY = {0x1BA: "ş", 0x1AA: "Ş"}  # symbols that do not have the number of their character
MODIFIERS = {"ctrl", "alt", "shift", "super"}
CLEANER_TIME = 20  # from the end of the wait of a cleaner to the moment when it has the keymap
KEY_TIME = 8  # what xdotool needs for one key without a delay


def symbol_of(character):
    number = ord(character)
    return number if number < 0x100 else 0x1000000 + number


def character_of(symbol):
    if symbol in LEGACY:
        return LEGACY[symbol]
    if 0x20 <= symbol < 0x7F or 0xA0 <= symbol < 0x100:
        return chr(symbol)
    if 0x1000000 < symbol <= 0x110FFFF:
        return chr(symbol - 0x1000000)
    return ""


def symbol_of_name(name):
    if name in NAMED:
        return NAMED[name]
    if name in ASCII_NAMES:
        return ASCII_NAMES[name]
    if len(name) == 1:
        return ord(name)
    if name.startswith("0x"):
        return int(name, 16)
    if name[0] == "U" and len(name) >= 5:
        return symbol_of(chr(int(name[1:], 16)))
    return 0


class Killed(BaseException):
    """The signal of a cancel or a timeout."""


class Den:
    def __init__(self, state, request):
        self.request = request
        self.clock = state.get("clock", 1000.0)
        self.keymap = {int(code): symbols for code, symbols in state.get("keymap", {}).items()} or self.layout()
        self.changes = state.get("changes") or [[0, code, symbols] for code, symbols in self.keymap.items()]
        self.keys = state.get("keys", [])  # [time, key code, shift, modifiers]
        self.rows = state.get("rows", [])
        self.vnc = state.get("vnc", [])  # key codes that the VNC server took for a person
        self.down = state.get("down", [])  # key codes whose key is down
        self.cleaners = state.get("cleaners", [])  # [end of the program, its arguments: the action and keep]
        self.events = sorted(request.get("events") or [])  # [time after the start, what, argument]
        self.start = self.clock
        self.program = None
        self.output = ""
        self.errors = ""

    def state(self):
        return {name: getattr(self, name) for name in ("clock", "keymap", "changes", "keys", "rows", "vnc", "down", "cleaners")}

    @staticmethod
    def layout():
        keymap = {}
        codes = iter(code for code in range(9, 256) if code not in SPARE)
        for pair in SHIFT_PAIRS:
            keymap[next(codes)] = [ord(pair[0]), ord(pair[1])]
        for name in ("Return", "Delete", "XF86AudioPlay", "BackSpace", "Tab", "Escape"):
            keymap[next(codes)] = [NAMED[name], 0]
        for code in codes:
            keymap[code] = [0xFFFFFF, 0]
        for code in SPARE:
            keymap[code] = [0, 0]
        return keymap

    # Time.

    def advance(self, ms):
        end = self.clock + ms
        while True:
            due = [(ended + arguments[1] + CLEANER_TIME, 0, [ended, arguments]) for ended, arguments in self.cleaners]
            due += [(self.start + event[0], 1, event) for event in self.events]
            due = sorted(item for item in due if item[0] <= end)
            if not due:
                break
            self.clock = max(self.clock, due[0][0])
            if due[0][1] == 0:
                self.cleaners.remove(due[0][2])
                ended, arguments = due[0][2]
                self.load_program()["free_key_codes"](FakeDisplay(self), *arguments, ended)
            else:
                self.events.remove(due[0][2])
                self.happen(due[0][2][1], due[0][2][2])
        self.clock = max(self.clock, end)

    def happen(self, what, argument):
        if what == "kill":
            raise Killed()
        if what == "layout":  # somebody runs setxkbmap
            for code, symbols in self.layout().items():
                self.put(code, symbols)
        present = [character_of(symbol) for symbols in self.keymap.values() for symbol in symbols]
        if what == "person" and argument not in present:  # the VNC server puts a letter on its highest free key code
            code = max(code for code, symbols in self.keymap.items() if not any(symbols))
            self.put(code, [symbol_of(argument), 0])
            self.vnc.append(code)
        if what == "take":  # another program takes spare key codes
            for code in [code for code, symbols in self.keymap.items() if not any(symbols)][:argument]:
                self.put(code, [0x1000400, 0])

    # The X server.

    def put(self, code, symbols):
        self.keymap[code] = symbols
        self.changes.append([self.clock, code, symbols])

    def put_like_xdotool(self, code, symbol):
        """The server makes a pair of one symbol of Latin-1. A capital letter goes to Shift."""
        character = character_of(symbol) if symbol < 0x100 else ""
        pair = [symbol, 0]
        if len(character.upper()) == 1 and character.upper() != character.lower() and ord(character.upper()) < 0x100:
            pair = [ord(character.lower()), ord(character.upper())]
        self.put(code, pair)

    def xtest_key(self):
        """The first key of XTEST changes the keyboard: the letters of the VNC server go away."""
        for code in self.vnc:
            self.put(code, [0, 0])
        self.vnc = []

    def press(self, code, shift, modifiers, hold):
        """A stop during the hold leaves the key down. The server drops the press of a key that is down."""
        self.xtest_key()
        if code not in self.down:
            self.keys.append([self.clock, code, shift, modifiers])
            self.down.append(code)
        self.advance(hold)
        self.down.remove(code)

    # xdotool. It reads the keymap at its start.

    def xdotool(self, arguments, stdin):
        table = {code: list(symbols) for code, symbols in self.keymap.items()}
        if arguments == ["-"]:  # a "sleep" is the time from the start of the key before it: the node and typekeys.py do that
            started = self.clock
            for line in stdin.splitlines():
                words = line.split(" ")
                if words[0] == "sleep":
                    self.advance(max(0, started + float(words[1]) * 1000 - self.clock))
                    continue
                if words[0] != "getmouselocation":
                    started = self.clock
                self.xdotool_line(words, table)
            return 0
        if arguments[-2:] == ["--file", "-"]:
            arguments = arguments[:-2] + ["--", stdin]
        self.xdotool_line(arguments, table)
        return 0

    def xdotool_line(self, words, table):
        command, rest, delay = words[0], words[1:], 12
        if command == "keyup":
            self.down = [code for code in self.down if "%03d" % code not in rest]
            return None
        if command == "getmouselocation":
            self.output += "x:1 y:1 screen:0 window:1\n"
            return None
        while rest and rest[0].startswith("--"):
            option = rest.pop(0)
            if option == "--delay":
                delay = int(rest.pop(0))
            if option == "--":
                break
        if command == "type":
            for character in " ".join(rest):
                self.xdotool_key(table, [], symbol_of(character), character, delay / 4)
        elif command == "key":
            for combination in rest:
                parts = combination.split("+")
                modifiers = [part for part in parts if part in MODIFIERS]
                for part in parts:
                    if part not in MODIFIERS:
                        self.xdotool_key(table, modifiers, symbol_of_name(part), "", delay / 2)
        return None

    def xdotool_key(self, table, modifiers, symbol, character, hold):
        for code in sorted(table):
            for level, candidate in enumerate(table[code]):
                if candidate and (candidate == symbol or character and character_of(candidate) == character):
                    self.press(code, level == 1, modifiers, KEY_TIME / 2 + hold)
                    return self.advance(KEY_TIME / 2 + hold)
        code = min(code for code, symbols in self.keymap.items() if not any(symbols))
        self.put_like_xdotool(code, symbol)
        self.press(code, False, modifiers, max(hold, 0.5))
        self.put(code, [0, 0])
        return self.advance(KEY_TIME + hold)

    # What the app gets: it takes each key late, and then reads the keymap of the server.

    def typed(self):
        late, stopped = self.request.get("late", 0), self.request.get("stopped")
        result = []
        for time, code, shift, modifiers in self.keys:
            read = time + late
            if stopped and self.start + stopped[0] <= time < self.start + stopped[1]:
                read = self.start + stopped[1]
            symbols = [0, 0]
            for when, changed, new in self.changes:
                if when <= read and changed == code:
                    symbols = new
            symbol = symbols[1 if shift or "shift" in modifiers else 0]
            names = [name for name, number in NAMED.items() if number == symbol]
            key = character_of(symbol) or ("\n" if symbol == 0xFF0D else names[0] if names else "")
            result.append("+".join(name for name in modifiers if name != "shift") + ("+" if set(modifiers) - {"shift"} else "") + key)
        return result

    # The exec.

    def run(self, command, stdin):
        if command[0] == "xmodmap":
            names = {symbol: name for name, symbol in list(ASCII_NAMES.items()) + list(NAMED.items())}
            for code, symbols in sorted(self.keymap.items()):
                known = [names.get(symbol) or character_of(symbol) or "NoSymbol" for symbol in symbols if any(symbols)]
                self.output += "keycode %3d = %s\n" % (code, " ".join(known))
            return 0
        if command[0] == "xdotool":
            return self.xdotool(command[1:], stdin)
        if command[:2] != ["/bin/sh", "-c"]:
            raise SystemExit("fakeden: unknown command %r" % command[:3])
        if "KNOLL_INPUT" in command[2]:  # the node stops an action. The keys that stay down are what counts here.
            if "xdotool keyup --delay 0 $(seq -w 8 255)" in command[2]:
                self.xdotool(["keyup"] + ["%03d" % code for code in range(8, 256)], "")
            return 0
        if len(command) > 4:  # the lines of a text, with Return between them
            if "read -r _" in command[2] and not stdin:
                return 1
            for number, line in enumerate(command[4:]):
                if number:
                    self.xdotool(["key", "--clearmodifiers", "Return"], "")
                if line:
                    self.xdotool(["type", "--clearmodifiers", "--delay", "12", "--", line], "")
            return 0
        if self.request.get("python") is False:
            return 41 if "exit 41" in command[2] else 127
        if not stdin:  # the node closes it when the keymap does not have a character
            return 1
        program = self.load_program(command[3])
        return program["type_job"](json.loads(stdin))

    def load_program(self, source=None):
        """The real program with a fake display, clock and process."""
        if self.program is None:
            if source is None:
                source = self.request["program"]
            den = self
            program = {"__name__": "typekeys"}
            exec(compile(source, "typekeys.py", "exec"), program)

            class Cleaner:
                def __init__(self, *arguments):
                    self.arguments = arguments
                    den.cleaner = self

                def wait(self):
                    den.end_program()
                    den.advance(self.arguments[1] + CLEANER_TIME)
                    return 0

            program["Display"] = lambda: FakeDisplay(den)
            program["Cleaner"] = Cleaner
            program["now"] = lambda: int(den.clock)
            program["sleep"] = lambda seconds: den.advance(seconds * 1000)
            program["run"] = lambda command, stdin: den.run(command, stdin)
            self.program = program
        return self.program

    cleaner = None

    def end_program(self):
        if self.cleaner:
            self.cleaners.append([int(self.clock), list(self.cleaner.arguments)])
            self.cleaner = None

    def execute(self):
        try:
            status = self.run(self.request["cmd"], self.request.get("stdin", ""))
        except Killed:
            status = 143
        except Exception as error:
            if type(error).__name__ != "Refusal":
                raise
            status, self.errors = error.code, str(error)
        self.end_program()
        return status


class FakeDisplay:
    """The methods of Display in typekeys.py."""

    def __init__(self, den):
        self.den = den
        if den.request.get("display") is False:
            raise den.program["Refusal"](43, "the X server does not answer")

    def lock(self):
        pass

    def unlock(self):
        self.den.advance(1)

    def use_xtest_keyboard(self):
        self.den.xtest_key()

    def release(self, codes):
        self.den.down = [code for code in self.den.down if code not in codes]
        return []

    def symbols(self):
        return {code: list(symbols) + [0] * 5 for code, symbols in self.den.keymap.items()}

    def put(self, code, symbols):
        self.den.put(code, list(symbols))

    def load_rows(self):
        return json.loads(json.dumps(self.den.rows))

    def save_rows(self, rows):
        self.den.rows = json.loads(json.dumps(rows))

    def symbol_of_name(self, name):
        return symbol_of_name(name)

    def character_of(self, symbol):
        return character_of(symbol)

    def cases_of(self, symbol):
        if symbol in LEGACY:
            return [0x1BA, 0x1AA]
        character = character_of(symbol)
        small, capital = character.lower(), character.upper()
        if len(small) != 1 or len(capital) != 1 or character > "\u052f":  # X11 knows fewer pairs than Unicode
            return [symbol, symbol]
        return [symbol_of(small), symbol_of(capital)]


def main():
    request = json.load(sys.stdin)
    den = Den(request.get("state") or {}, request)
    if request["cmd"]:
        status = den.execute()
    else:  # only time goes by
        status = 0
    den.advance(request.get("then") or 0)
    json.dump({"state": den.state(), "exit": status, "stdout": den.output, "stderr": den.errors, "typed": den.typed(),
               "keymap": {code: symbols for code, symbols in den.keymap.items() if code in SPARE and any(symbols)}, "clock": den.clock}, sys.stdout)


main()
