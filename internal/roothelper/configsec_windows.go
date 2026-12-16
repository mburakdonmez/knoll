package roothelper

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Only SYSTEM and the admins write the config folder and file; users read them.
const (
	configDirSDDL  = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FR;;;BU)"
	configFileSDDL = "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)"
)

func securityAttributes(sddl string) (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

// prepareConfigDir makes the config folder with its ACL in one call. A user may have made the folder
// before, so an existing folder must pass checkDir: it is refused, never repaired.
func prepareConfigDir(dir string) error {
	sa, err := securityAttributes(configDirSDDL)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	err = windows.CreateDirectory(p, sa)
	if err == nil || !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	s, err := pathSecurity(dir)
	if err == nil {
		err = s.checkDir()
	}
	if err != nil {
		return fmt.Errorf("%s: %w; remove it and set up the helper again", dir, err)
	}
	return nil
}

// writeConfigFile writes a new file with the config ACL in one call: CREATE_NEW applies the descriptor.
func writeConfigFile(path string, data []byte) error {
	sa, err := securityAttributes(configFileSDDL)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return &os.PathError{Op: "create", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// checkOwner refuses a config that SYSTEM or the admins do not own, or that another account may write.
func checkOwner(f *os.File) error {
	s, err := handleSecurity(windows.Handle(f.Fd()))
	if err != nil {
		return err
	}
	return s.check()
}

// pathSecurity reads the security of path itself: a link or junction is not followed.
func pathSecurity(path string) (winSecurity, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return winSecurity{}, err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return winSecurity{}, err
	}
	defer windows.CloseHandle(h)
	return handleSecurity(h)
}

// handleSecurity reads the attributes, the owner and the DACL of an open file or folder.
func handleSecurity(h windows.Handle) (winSecurity, error) {
	var s winSecurity
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return s, err
	}
	s.Attrs = fi.FileAttributes
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return s, err
	}
	if owner, _, err := sd.Owner(); err != nil {
		return s, err
	} else if owner != nil {
		s.Owner = owner.String()
	}
	dacl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || (err == nil && dacl == nil) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.HasDACL = true
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return s, err
		}
		a := winACE{Type: ace.Header.AceType, Mask: uint32(ace.Mask)}
		switch a.Type {
		case 0, 1, 9, 10: // allowed, denied and their callback types: the SID follows the mask
			a.SID = (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		}
		s.DACL = append(s.DACL, a)
	}
	return s, nil
}
