//go:build windows

package secrets

import (
	"errors"
	"slices"
	"unsafe"

	"golang.org/x/sys/windows"
)

func dataBlob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

// takeBlob copies the output of DPAPI, zeroes it and frees it.
func takeBlob(out windows.DataBlob) []byte {
	if out.Data == nil {
		return nil
	}
	buf := unsafe.Slice(out.Data, out.Size)
	res := slices.Clone(buf)
	clear(buf)
	windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return res
}

func dpapiProtect(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("nothing to seal")
	}
	name, err := windows.UTF16PtrFromString(keychainLabel)
	if err != nil {
		return nil, err
	}
	var out windows.DataBlob
	if err := windows.CryptProtectData(dataBlob(data), name, dataBlob(dpapiEntropy), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

func dpapiUnprotect(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("the blob is empty")
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(dataBlob(blob), nil, dataBlob(dpapiEntropy), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}
