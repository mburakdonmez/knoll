//go:build !windows

package update

import "time"

// holdPID does nothing: here the server keeps its process id at the restart (exec).
func holdPID(int, time.Time) (release func(), same bool) { return func() {}, true }

// endRestarted does nothing: here the new version is the process of the server (exec).
func (u *Updater) endRestarted(func(pid int) bool) {}
