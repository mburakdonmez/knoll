package roothelper

import (
	"strings"
	"testing"
)

const (
	testUserSID = "S-1-5-21-1-2-3-1001"
	sidUsers    = "S-1-5-32-545"
	fileAll     = 0x1f01ff // FILE_ALL_ACCESS
	fileRead    = 0x120089 // FILE_GENERIC_READ | FILE_EXECUTE
)

// The ACL that prepareConfigDir gives, as Windows reads it back.
func goodConfigDir() winSecurity {
	return winSecurity{Attrs: fileAttributeDirectory, Owner: sidAdmins, HasDACL: true, DACL: []winACE{
		{Mask: fileAll, SID: sidSystem}, {Mask: fileAll, SID: sidAdmins}, {Mask: fileRead, SID: sidUsers},
	}}
}

func TestWinSecurityCheck(t *testing.T) {
	if err := goodConfigDir().checkDir(); err != nil {
		t.Fatalf("the config folder of the setup: %v", err)
	}
	ok := map[string]func(*winSecurity){
		"owner SYSTEM":  func(s *winSecurity) { s.Owner = sidSystem },
		"CREATOR OWNER": func(s *winSecurity) { s.DACL = append(s.DACL, winACE{Mask: fileAll, SID: sidCreatorOwner}) },
		"a user may not write": func(s *winSecurity) {
			s.DACL = append(s.DACL, winACE{Type: aceTypeDenied, Mask: fileAll, SID: testUserSID})
		},
		"an empty ACL":         func(s *winSecurity) { s.DACL = nil },
		"a user may only read": func(s *winSecurity) { s.DACL = append(s.DACL, winACE{Mask: fileRead, SID: testUserSID}) },
	}
	for name, change := range ok {
		s := goodConfigDir()
		change(&s)
		if err := s.checkDir(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]struct {
		change func(*winSecurity)
		want   string
	}{
		"junction":               {func(s *winSecurity) { s.Attrs |= fileAttributeReparsePoint }, "reparse point"},
		"user owner":             {func(s *winSecurity) { s.Owner = testUserSID }, "owner " + testUserSID},
		"NULL DACL":              {func(s *winSecurity) { s.HasDACL, s.DACL = false, nil }, "no ACL"},
		"a file":                 {func(s *winSecurity) { s.Attrs = 0 }, "not a folder"},
		"user full":              {func(s *winSecurity) { s.DACL = append(s.DACL, winACE{Mask: fileAll, SID: testUserSID}) }, testUserSID},
		"users add file":         {func(s *winSecurity) { s.DACL = append(s.DACL, winACE{Mask: 0x2, SID: sidUsers}) }, sidUsers},
		"users WRITE_DAC":        {func(s *winSecurity) { s.DACL = append(s.DACL, winACE{Mask: fileRead | 0x40000, SID: sidUsers}) }, sidUsers},
		"everyone GENERIC_WRITE": {func(s *winSecurity) { s.DACL = append(s.DACL, winACE{Mask: 0x40000000, SID: "S-1-1-0"}) }, "S-1-1-0"},
		"object entry":           {func(s *winSecurity) { s.DACL = append(s.DACL, winACE{Type: 5, Mask: 0x2}) }, "type 5"},
	}
	for name, c := range bad {
		s := goodConfigDir()
		c.change(&s)
		if err := s.checkDir(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.want)
		}
	}
}
