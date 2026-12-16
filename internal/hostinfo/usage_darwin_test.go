package hostinfo

import (
	"encoding/binary"
	"testing"
)

func TestParseDarwinLoad(t *testing.T) {
	raw := make([]byte, 24)
	binary.LittleEndian.PutUint32(raw[0:], 2048)
	binary.LittleEndian.PutUint32(raw[4:], 1024)
	binary.LittleEndian.PutUint32(raw[8:], 512)
	binary.LittleEndian.PutUint64(raw[16:], 2048)
	l1, l5, l15, ok := parseDarwinLoad(raw)
	if !ok || l1 != 1 || l5 != 0.5 || l15 != 0.25 {
		t.Fatalf("%v %v %v %v", l1, l5, l15, ok)
	}
}
