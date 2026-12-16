package roothelper

// DefaultPaths are the places of the helper on macOS: a LaunchDaemon.
func DefaultPaths() Paths {
	return Paths{
		Config:  "/etc/knoll/root.json",
		Socket:  "/var/run/knoll-root.sock",
		Exe:     "/Library/PrivilegedHelperTools/com.mburakdonmez.knoll.root",
		Service: "com.mburakdonmez.knoll.root",
	}
}
