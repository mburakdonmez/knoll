//go:build !linux

package update

// HostMachine is "": only Linux nodes restart the relay service of their machine (method system).
func HostMachine() string { return "" }

// HostUnit is "": no systemd outside Linux.
func HostUnit() string { return "" }
