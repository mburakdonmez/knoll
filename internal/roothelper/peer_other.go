//go:build !linux && !darwin && !windows

package roothelper

import (
	"errors"
	"net"
)

func peerCaller(net.Conn) (Caller, error) {
	return Caller{}, errors.New("this system has no peer credentials for the root helper")
}
