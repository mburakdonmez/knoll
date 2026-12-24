"""The X server and the system calls for typekeys.py. The node sends the two files as one program."""

import ctypes
import functools

NO_KEYMAP = 43  # the exit code


class Refusal(Exception):
    def __init__(self, code, detail=""):
        super().__init__(detail)
        self.code = code


class Display:
    """The X server: the keymap, and a property with the key codes of this program."""

    def __init__(self):
        try:
            self.x11 = ctypes.CDLL("libX11.so.6")
            self.xtest = ctypes.CDLL("libXtst.so.6")
            self.xkb = ctypes.CDLL("libxkbcommon.so.0")
        except OSError as error:
            raise Refusal(NO_KEYMAP, str(error))
        self.declare_functions()
        self.server = self.x11.XOpenDisplay(None)
        if not self.server:
            raise Refusal(NO_KEYMAP, "the X server does not answer")
        self.root = self.x11.XDefaultRootWindow(self.server)
        self.property = self.x11.XInternAtom(self.server, b"_KNOLL_KEYS", False)

    def declare_functions(self):
        number, long, pointer, text = ctypes.c_int, ctypes.c_ulong, ctypes.c_void_p, ctypes.c_char_p
        for library, name, result, arguments in (
            (self.x11, "XOpenDisplay", pointer, [text]),
            (self.x11, "XDefaultRootWindow", long, [pointer]),
            (self.x11, "XInternAtom", long, [pointer, text, number]),
            (self.x11, "XGrabServer", number, [pointer]),
            (self.x11, "XUngrabServer", number, [pointer]),
            (self.x11, "XSync", number, [pointer, number]),
            (self.x11, "XFree", number, [pointer]),
            (self.x11, "XStringToKeysym", long, [text]),
            (self.x11, "XQueryKeymap", number, [pointer, text]),
            (self.x11, "XConvertCase", None, [long, pointer, pointer]),
            (self.x11, "XDisplayKeycodes", number, [pointer] * 3),
            (self.x11, "XGetKeyboardMapping", ctypes.POINTER(long), [pointer, ctypes.c_ubyte, number, pointer]),
            (self.x11, "XChangeKeyboardMapping", number, [pointer, number, number, pointer, number]),
            (self.x11, "XChangeProperty", number, [pointer, long, long, long, number, number, text, number]),
            (self.x11, "XGetWindowProperty", number,
             [pointer, long, long, ctypes.c_long, ctypes.c_long, number, long] + [pointer] * 5),
            (self.xtest, "XTestFakeKeyEvent", number, [pointer, ctypes.c_uint, number, long]),
            (self.xkb, "xkb_keysym_to_utf32", ctypes.c_uint32, [ctypes.c_uint32]),
        ):
            function = getattr(library, name)
            function.restype = result
            function.argtypes = arguments

    def lock(self):
        """No other X client can change the keymap until unlock."""
        self.x11.XGrabServer(self.server)

    def unlock(self):
        self.x11.XUngrabServer(self.server)
        self.x11.XSync(self.server, False)

    def use_xtest_keyboard(self):
        """Changes to the keyboard that xdotool uses.

        The VNC server puts a letter that a person types on a key code of its own keyboard only. The first key
        of xdotool changes the keyboard, and the letter is gone. Without this call, the program would find the
        letter in the keymap and give it no key code. The release of a key that nobody holds has no effect in
        the apps.
        """
        lowest, _ = self.key_code_range()
        self.xtest.XTestFakeKeyEvent(self.server, lowest, False, 0)
        self.x11.XSync(self.server, False)

    def held(self, codes):
        """The codes whose key is down."""
        state = ctypes.create_string_buffer(32)
        self.x11.XQueryKeymap(self.server, state)
        return [code for code in codes if state.raw[code // 8] >> code % 8 & 1]

    def release(self, codes):
        """Releases the keys of codes, for example after a killed xdotool. Returns the codes whose key stays down.

        The X server repeats a key that is down with each new character of its key code, and it drops the next press.
        """
        held = self.held(codes)
        if not held:
            return held
        for code in held:
            self.xtest.XTestFakeKeyEvent(self.server, code, False, 0)
        self.x11.XSync(self.server, False)
        return self.held(codes)

    def key_code_range(self):
        lowest, highest = ctypes.c_int(), ctypes.c_int()
        self.x11.XDisplayKeycodes(self.server, ctypes.byref(lowest), ctypes.byref(highest))
        return lowest.value, highest.value

    def symbols(self):
        """The symbols of each key code. A spare key code has only zeros."""
        lowest, highest = self.key_code_range()
        count = highest - lowest + 1
        width = ctypes.c_int()
        table = self.x11.XGetKeyboardMapping(self.server, lowest, count, ctypes.byref(width))
        values = table[:count * width.value]
        self.x11.XFree(table)
        return {lowest + i: values[i * width.value:(i + 1) * width.value] for i in range(count)}

    def put(self, code, symbols):
        """Sets the symbols of a key code without and with Shift."""
        self.x11.XChangeKeyboardMapping(self.server, code, 2, (ctypes.c_ulong * 2)(*symbols), 1)

    XA_STRING = 31

    def load_rows(self):
        kind, width, length, rest = ctypes.c_ulong(), ctypes.c_int(), ctypes.c_ulong(), ctypes.c_ulong()
        value = ctypes.c_void_p()
        self.x11.XGetWindowProperty(
            self.server, self.root, self.property, 0, 1 << 16, False, self.XA_STRING, ctypes.byref(kind),
            ctypes.byref(width), ctypes.byref(length), ctypes.byref(rest), ctypes.byref(value))
        if not value.value:
            return []
        content = ctypes.string_at(value.value, length.value)
        self.x11.XFree(value)
        return json.loads(content or b"[]")

    def save_rows(self, rows):
        content = json.dumps(rows).encode()
        self.x11.XChangeProperty(self.server, self.root, self.property, self.XA_STRING, 8, 0, content, len(content))

    def symbol_of_name(self, name):
        """The symbol of a key name, or 0."""
        return self.x11.XStringToKeysym(name.encode())

    @functools.lru_cache(maxsize=None)
    def character_of(self, symbol):
        """The character of a symbol, or an empty string. Two symbols can have the same character."""
        number = self.xkb.xkb_keysym_to_utf32(symbol)
        return chr(number) if number else ""

    def cases_of(self, symbol):
        """The small and the capital letter of a symbol. They are the same when it is not a letter with two cases."""
        small, capital = ctypes.c_ulong(), ctypes.c_ulong()
        self.x11.XConvertCase(symbol, ctypes.byref(small), ctypes.byref(capital))
        return [small.value, capital.value]


def name_process(name):
    """Sets the name of this process. The node stops all the processes of an action but the one with this name."""
    ctypes.CDLL(None).prctl(15, name.encode(), 0, 0, 0)  # PR_SET_NAME


