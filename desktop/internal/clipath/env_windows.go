//go:build windows

package clipath

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// TestEnvKeyVar names a key under HKCU that replaces HKCU\Environment, so a
// test run never changes the real user PATH.
const TestEnvKeyVar = "KNOLL_DESKTOP_TEST_ENV_KEY"

type registryEnv struct {
	key       string
	broadcast bool
}

// NewUserEnv returns the user PATH in HKCU\Environment, or in the key that
// $KNOLL_DESKTOP_TEST_ENV_KEY names.
func NewUserEnv() UserEnv {
	if k := os.Getenv(TestEnvKeyVar); k != "" {
		return &registryEnv{key: k}
	}
	return &registryEnv{key: `Environment`, broadcast: true}
}

func (e *registryEnv) Path() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, e.key, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer k.Close()
	v, _, err := k.GetStringValue("Path")
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	return v, err
}

func (e *registryEnv) SetPath(value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, e.key, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	// REG_EXPAND_SZ keeps entries such as %USERPROFILE%\bin working.
	if err := k.SetExpandStringValue("Path", value); err != nil {
		return err
	}
	if e.broadcast {
		broadcastEnvironment()
	}
	return nil
}

var procSendMessageTimeout = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

// broadcastEnvironment tells Explorer and other programs to reload the environment (WM_SETTINGCHANGE).
func broadcastEnvironment() {
	const (
		hwndBroadcast   = 0xffff
		wmSettingChange = 0x001A
		smtoAbortIfHung = 0x0002
	)
	env, _ := windows.UTF16PtrFromString("Environment")
	var result uintptr
	procSendMessageTimeout.Call(hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(env)),
		smtoAbortIfHung, 5000, uintptr(unsafe.Pointer(&result)))
}
