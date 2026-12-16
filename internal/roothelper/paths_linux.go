package roothelper

// DefaultPaths are the places of the helper on Linux: a systemd system service.
func DefaultPaths() Paths {
	return Paths{
		Config:  "/etc/knoll/root.json",
		Socket:  "/run/knoll-root.sock",
		Exe:     "/usr/local/lib/knoll/knoll-root",
		Service: "knoll-root.service",
	}
}
