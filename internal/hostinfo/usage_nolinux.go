//go:build !linux

package hostinfo

import "time"

// read: only Linux shows the engine processes to Knoll (elsewhere the
// engine runs in a virtual machine).
func (s *EngineScanner) read(time.Time) (float64, int64, bool) { return 0, 0, false }
