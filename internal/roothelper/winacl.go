package roothelper

import (
	"errors"
	"fmt"
)

// Checks of the Windows config folder and file over plain data, so that tests run on every system.

const (
	sidSystem       = "S-1-5-18"
	sidAdmins       = "S-1-5-32-544"
	sidCreatorOwner = "S-1-3-0"

	aceTypeDenied             = 1     // ACCESS_DENIED_ACE_TYPE
	fileAttributeDirectory    = 0x10  // FILE_ATTRIBUTE_DIRECTORY
	fileAttributeReparsePoint = 0x400 // FILE_ATTRIBUTE_REPARSE_POINT

	// Write data/add file, append/add folder, write EA, delete child, write attributes, DELETE, WRITE_DAC, WRITE_OWNER, GENERIC_ALL, GENERIC_WRITE.
	winWriteMask = 0x2 | 0x4 | 0x10 | 0x40 | 0x100 | 0x10000 | 0x40000 | 0x80000 | 0x10000000 | 0x40000000
)

// winACE is one DACL entry. SID is empty for an entry type without a plain SID (object entries).
type winACE struct {
	Type uint8
	Mask uint32
	SID  string
}

// winSecurity is the security of a file or folder. HasDACL is false for a missing or NULL DACL (full access for all).
type winSecurity struct {
	Attrs   uint32
	Owner   string
	HasDACL bool
	DACL    []winACE
}

func winAdminSID(sid string) bool { return sid == sidSystem || sid == sidAdmins }

// check refuses a reparse point, an owner other than SYSTEM or Administrators, and write access for other accounts.
// CREATOR OWNER is allowed: only the accounts that may write the folder can create an entry in it.
func (s winSecurity) check() error {
	if s.Attrs&fileAttributeReparsePoint != 0 {
		return errors.New("it is a reparse point (a symbolic link or junction)")
	}
	if !winAdminSID(s.Owner) {
		return fmt.Errorf("its owner %s is not SYSTEM or Administrators", s.Owner)
	}
	if !s.HasDACL {
		return errors.New("it has no ACL, so everybody may write it")
	}
	for _, a := range s.DACL {
		if a.Type == aceTypeDenied || a.Mask&winWriteMask == 0 || winAdminSID(a.SID) || a.SID == sidCreatorOwner {
			continue
		}
		if a.SID == "" {
			return fmt.Errorf("its ACL has an entry of type %d that may let another account write it", a.Type)
		}
		return fmt.Errorf("its ACL lets %s write it", a.SID)
	}
	return nil
}

// checkDir is check for a folder.
func (s winSecurity) checkDir() error {
	if err := s.check(); err != nil {
		return err
	}
	if s.Attrs&fileAttributeDirectory == 0 {
		return errors.New("it is not a folder")
	}
	return nil
}
