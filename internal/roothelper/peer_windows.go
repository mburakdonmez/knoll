package roothelper

import (
	"errors"
	"net"
	"runtime"

	"golang.org/x/sys/windows"
)

var procImpersonate = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

// peerCaller reads the SID of the client of a named pipe from its token (ImpersonateNamedPipeClient).
func peerCaller(conn net.Conn) (Caller, error) {
	fc, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return Caller{}, errors.New("not a named pipe")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if r, _, err := procImpersonate.Call(fc.Fd()); r == 0 {
		return Caller{}, err
	}
	var tok windows.Token
	err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &tok)
	if rerr := windows.RevertToSelf(); rerr != nil {
		panic("RevertToSelf: " + rerr.Error()) // the thread must not keep the identity of the client
	}
	if err != nil {
		return Caller{}, err
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return Caller{}, err
	}
	return Caller{UID: -1, SID: tu.User.Sid.String()}, nil
}
