// Package roothelper is the Knoll root helper: a small service that runs as root (LocalSystem
// on Windows) and does a closed list of operations for the users that its root-owned config
// allows. Knoll itself stays unprivileged. The helper is set up once (the first install, or one
// admin prompt at the next upgrade); after that Knoll never asks for a password.
//
// Transport: a local stream socket (a unix socket on Linux and macOS, a named pipe on Windows),
// one request per connection. The kernel tells the helper who connected (SO_PEERCRED,
// LOCAL_PEERCRED, the client token of the pipe). The helper has no network listener.
// See docs/security.md, "The root helper".
package roothelper

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

// ProtocolVersion is the version of the request format.
const ProtocolVersion = 1

// The operations of the helper: the closed list. A request with another op is refused.
const (
	OpPing                 = "ping"                   // the version and the operations of the helper
	OpHelperUpdate         = "helper.update"          // replace the helper binary with the one of a signed release, then restart
	OpBinaryBackup         = "binary.backup"          // copy a Knoll binary to <path>.knoll-backup
	OpBinaryInstall        = "binary.install"         // install the knoll of a signed release archive at a known path
	OpBinaryRestore        = "binary.restore"         // put <path>.knoll-backup back
	OpBinaryDropBackup     = "binary.drop-backup"     // remove <path>.knoll-backup
	OpDebInstall           = "deb.install"            // install a signed knoll .deb (Linux)
	OpServiceRestart       = "service.restart"        // restart a Knoll system service (systemd unit, launchd job)
	OpEngineSetup          = "engine.setup"           // set up the built-in engine service (Linux)
	OpEngineSystemctl      = "engine.systemctl"       // start, stop or restart the built-in engine service (Linux)
	OpEngineRemove         = "engine.remove"          // remove the built-in engine service and its data (Linux)
	OpEngineConfig         = "engine.config"          // write the daemon.json of the built-in engine (Linux)
	OpEngineReload         = "engine.reload"          // reload the built-in engine (SIGHUP) (Linux)
	OpEngineGVisorSwap     = "engine.gvisor-swap"     // place the pinned gVisor release and point bin/runsc to it (Linux)
	OpEngineGVisorRollback = "engine.gvisor-rollback" // point bin/runsc back to the old release (Linux)
	OpEngineGVisorPrune    = "engine.gvisor-prune"    // delete the gVisor releases but one (Linux)
	OpDockerConfigRead     = "docker.config-read"     // read the daemon config of the running Docker Engine (Linux)
	OpDockerConfigSet      = "docker.config-set"      // write or remove that daemon config (Linux)
	OpDockerRestart        = "docker.restart"         // restart the systemd unit of the running Docker Engine (Linux)
	OpGVisorInstall        = "gvisor.install"         // install a checked gVisor release for Docker Engine (Linux)
	OpGVisorPrune          = "gvisor.prune"           // remove the other gVisor releases (Linux)
)

// Error codes of a refused or failed request.
const (
	CodeDenied    = "denied"    // the caller is not an allowed user
	CodeUnknown   = "unknown"   // no such operation
	CodeBadArgs   = "bad_args"  // the arguments do not decode
	CodeRefused   = "refused"   // the arguments name a path, unit or file that the helper does not accept
	CodeSignature = "signature" // the signature or the checksum of a release file does not verify
	CodeFailed    = "failed"    // the operation ran and failed
)

// Error is a refusal or a failure of the helper.
type Error struct {
	Code string `json:"code"`
	Msg  string `json:"message"`
}

func (e *Error) Error() string { return e.Msg }

// Errorf is an *Error with code.
func Errorf(code, format string, args ...any) error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// IsCode reports whether err is an *Error with code.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Request is the one line that a client writes.
type Request struct {
	V    int             `json:"v"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
}

// Frame is one line that the helper writes: an output line, then one last frame with Done.
type Frame struct {
	Line   string          `json:"line,omitempty"`
	Done   bool            `json:"done,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Err    *Error          `json:"error,omitempty"`
}

// PingResult is the answer of OpPing.
type PingResult struct {
	Version string   `json:"version"`
	Ops     []string `json:"ops"`
	UID     int      `json:"uid"` // the caller, as the helper sees it
	// Binaries are the Knoll binaries that binary.* may replace ([] when none). nil: a helper of
	// Knoll 0.2.27 or older, which does not tell.
	Binaries []string `json:"binaries"`
}

// Has reports whether the helper knows op.
func (p PingResult) Has(op string) bool { return slices.Contains(p.Ops, op) }

// Refused are the paths of paths that the helper tells it may not replace. A helper that does not
// tell its binaries refuses none here: its refusal shows at the call.
func (p PingResult) Refused(paths []string) []string {
	if p.Binaries == nil {
		return nil
	}
	var out []string
	for _, path := range paths {
		if !slices.Contains(p.Binaries, path) {
			out = append(out, path)
		}
	}
	return out
}

// The arguments of the operations.
type (
	// BinaryArgs: OpBinaryBackup, OpBinaryRestore, OpBinaryDropBackup (Target), OpBinaryInstall and
	// OpHelperUpdate (Archive, Version; SHA256SUMS and SHA256SUMS.sig are next to Archive).
	BinaryArgs struct {
		Target  string `json:"target,omitempty"`
		Archive string `json:"archive,omitempty"`
		Version string `json:"version,omitempty"`
	}
	// DebArgs: OpDebInstall. SHA256SUMS and SHA256SUMS.sig are next to Deb.
	DebArgs struct {
		Deb string `json:"deb"`
	}
	// ServiceArgs: OpServiceRestart. Name is a systemd unit (Linux) or a launchd label (macOS).
	ServiceArgs struct {
		Name string `json:"name"`
	}
	// EngineArgs: the engine operations. Docker and GVisor are the downloaded release archives
	// (engine.setup); the helper checks them against the checksums built into Knoll.
	EngineArgs struct {
		Name   string `json:"name"`
		Group  string `json:"group,omitempty"`
		Bridge string `json:"bridge,omitempty"`
		Subnet string `json:"subnet,omitempty"`
		Docker string `json:"docker,omitempty"`
		GVisor string `json:"gvisor,omitempty"`
		Verb   string `json:"verb,omitempty"`   // engine.systemctl: start, stop or restart
		From   string `json:"from,omitempty"`   // engine.gvisor-*: the gVisor release that runs now
		To     string `json:"to,omitempty"`     // engine.gvisor-*: the release to switch to (prune: to keep)
		Config []byte `json:"config,omitempty"` // engine.config: the daemon.json
	}
	// DockerConfigArgs: OpDockerConfigRead and OpDockerConfigSet. Path must be the --config-file
	// of a running dockerd. Data nil removes the file.
	DockerConfigArgs struct {
		Path   string `json:"path"`
		Data   []byte `json:"data,omitempty"`
		Remove bool   `json:"remove,omitempty"`
		Backup bool   `json:"backup,omitempty"` // keep a copy as <path>.bak-knoll first
	}
	// DockerConfigResult: OpDockerConfigRead. Exists false: no file.
	DockerConfigResult struct {
		Exists bool   `json:"exists"`
		Data   []byte `json:"data,omitempty"`
	}
	// DockerRestartArgs: OpDockerRestart. Unit must run a dockerd.
	DockerRestartArgs struct {
		Unit string `json:"unit"`
	}
	// GVisorArgs: OpGVisorInstall (Tarball, Release) and OpGVisorPrune (Keep; "" removes all).
	GVisorArgs struct {
		Tarball string `json:"tarball,omitempty"`
		Release string `json:"release,omitempty"`
		Keep    string `json:"keep,omitempty"`
	}
	// GVisorResult: OpGVisorInstall. Runsc is the installed runsc.
	GVisorResult struct {
		Runsc string `json:"runsc"`
	}
)

// User is a user that may call the helper: a uid (Linux, macOS) or a SID (Windows).
type User struct {
	UID  int    `json:"uid"`
	SID  string `json:"sid,omitempty"`
	Name string `json:"name,omitempty"`
}

// Config is the root-owned config of the helper (Paths.Config).
type Config struct {
	Users    []User   `json:"users"`
	Socket   string   `json:"socket"`             // the unix socket, or the name of the pipe
	Service  string   `json:"service"`            // the systemd unit, launchd label or Windows service of the helper
	Exe      string   `json:"exe"`                // the helper binary (root-owned)
	Binaries []string `json:"binaries,omitempty"` // the Knoll binaries that binary.* may replace
	Units    []string `json:"units,omitempty"`    // more system services that service.restart may restart
}

// Allowed reports whether uid (or sid on Windows) may call the helper. Root may: it can do all of it anyway.
func (c *Config) Allowed(uid int, sid string) bool {
	if sid == "" && uid == 0 {
		return true
	}
	for _, u := range c.Users {
		if sid != "" && u.SID != "" {
			if u.SID == sid {
				return true
			}
			continue
		}
		if sid == "" && u.SID == "" && u.UID == uid {
			return true
		}
	}
	return false
}

// HasBinary reports whether path is one of the binaries that the helper may replace.
func (c *Config) HasBinary(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && slices.Contains(c.Binaries, path) && path != c.Exe
}

// AllowedBinaries are the binaries that HasBinary accepts, never nil (PingResult.Binaries).
func (c *Config) AllowedBinaries() []string {
	out := []string{}
	for _, b := range c.Binaries {
		if c.HasBinary(b) {
			out = append(out, b)
		}
	}
	return out
}

// AddUser adds u when it is not in the list.
func (c *Config) AddUser(u User) {
	for i, have := range c.Users {
		if (u.SID != "" && have.SID == u.SID) || (u.SID == "" && have.SID == "" && have.UID == u.UID) {
			c.Users[i].Name = u.Name
			return
		}
	}
	c.Users = append(c.Users, u)
}

// AddBinary adds path when it is not in the list.
func (c *Config) AddBinary(path string) {
	if path != "" && !slices.Contains(c.Binaries, path) {
		c.Binaries = append(c.Binaries, path)
	}
}

// validate checks the fields that the helper uses.
func (c *Config) validate() error {
	if len(c.Users) == 0 {
		return errors.New("no users")
	}
	if c.Socket == "" || c.Service == "" || c.Exe == "" {
		return errors.New("socket, service and exe are required")
	}
	for _, p := range append([]string{c.Exe}, c.Binaries...) {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("%q is not a clean absolute path", p)
		}
	}
	if runtime.GOOS != "windows" && !filepath.IsAbs(c.Socket) {
		return fmt.Errorf("socket %q is not an absolute path", c.Socket)
	}
	return nil
}

// LoadConfig reads the config at path. Outside of tests only root (on Windows: SYSTEM or the admins)
// may own and write the file (checkOwner).
func LoadConfig(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := checkOwner(f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var c Config
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// writeConfig writes c to path: root-owned with mode 0644, or on Windows admin-owned with an admin-only ACL.
func writeConfig(path string, c *Config) error {
	if err := c.validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := writeConfigFile(tmp, append(b, '\n')); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Paths are the places of one helper installation.
type Paths struct {
	Config  string `json:"config"`
	Socket  string `json:"socket"`
	Exe     string `json:"exe"`
	Service string `json:"service"`
}

// SocketEnv names the socket (pipe) that a client uses instead of the default one: the test helper.
const SocketEnv = "KNOLL_ROOT_SOCKET"
