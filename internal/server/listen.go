package server

import (
	"errors"
	"fmt"
	"net"
	"syscall"
)

// listen opens a TCP listener on addr. When another program holds the port, the error names
// the address and the flag, environment variable and config.json key that choose another one.
func listen(what, addr, flag, env, key string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	if AddrInUse(err) {
		return nil, fmt.Errorf("%s: the address %s is in use by another program (for example a second Knoll server). "+
			"Stop that program, or choose another address with --%s, the environment variable %s or the key %q in config.json: %w",
			what, addr, flag, env, key, err)
	}
	return nil, fmt.Errorf("%s on %s: %w", what, addr, err)
}

// wsaeAddrInUse is WSAEADDRINUSE of Windows, which syscall.EADDRINUSE does not match.
const wsaeAddrInUse = syscall.Errno(10048)

// AddrInUse reports whether err is a listener whose address another program holds.
func AddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, wsaeAddrInUse)
}
