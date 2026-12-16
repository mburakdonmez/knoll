package roothelper

import "testing"

// The pipe gives read and write only to SYSTEM, the admins and the users of the config.
func TestPipeSDDL(t *testing.T) {
	c := &Config{Users: []User{{SID: "S-1-5-21-1-2-3-1001"}, {UID: 1000}}}
	want := "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;S-1-5-21-1-2-3-1001)"
	if got := pipeSDDL(c); got != want {
		t.Fatalf("%s, want %s", got, want)
	}
	if !c.Allowed(-1, "S-1-5-21-1-2-3-1001") || c.Allowed(-1, "S-1-5-21-1-2-3-1002") || c.Allowed(1000, "S-1-5-18") {
		t.Fatal("Allowed")
	}
}
