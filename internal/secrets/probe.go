package secrets

import (
	"context"
	"fmt"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Test hooks of Probe.
var (
	readCgroup    = func() ([]byte, error) { return os.ReadFile("/proc/self/cgroup") }
	secretService = secretServiceReason
)

// Probe checks each store on this host without side effects: it reads no
// key and writes nothing. The order is Kinds without auto first.
func Probe(ctx context.Context, o Options) []model.SecretsStoreOption {
	o = o.withDefaults()
	out := make([]model.SecretsStoreOption, 0, len(Kinds))
	for _, kind := range Kinds {
		out = append(out, probeKind(ctx, kind, o))
	}
	return out
}

func probeKind(ctx context.Context, kind string, o Options) model.SecretsStoreOption {
	opt := model.SecretsStoreOption{Kind: kind, Available: true}
	notOn := func(system string) {
		opt.Available, opt.Reason = false, "It works only on "+system+"."
	}
	switch kind {
	case KindAuto:
		opt.Picks = AutoKind(o)
		opt.Note = "Picks the best store of this host: now " + opt.Picks + "."
		if opt.Picks == KindFile {
			opt.Passphrase = o.PassphraseFile == ""
		}
	case KindFile:
		if o.PassphraseFile != "" {
			opt.Note = "Sealed with the passphrase in " + o.PassphraseFile + ". The relay starts without help."
		} else {
			opt.Passphrase = true
			opt.Note = "Sealed with a passphrase that you type here. After each restart, secrets stay locked until an operator unlocks them."
		}
	case KindFilePlain:
		opt.Note = "No encryption: anyone who can read the relay data folder can read every secret. Use it for tests only."
	case KindKeychain:
		if goos != "darwin" {
			notOn("macOS")
			break
		}
		probeKeychain(ctx, o, &opt)
	case KindDPAPI:
		if goos != "windows" {
			notOn("Windows")
			break
		}
		opt.Note = "Sealed with Windows DPAPI for the account that runs the relay."
	case KindSecretService:
		if goos != "linux" {
			notOn("Linux")
			break
		}
		if why := secretService(ctx, o); why != "" {
			opt.Available, opt.Reason = false, why
			break
		}
		opt.Note = "The default keyring of the desktop session (GNOME Keyring, KWallet). It must be unlocked when the relay starts."
	case KindSystemdCreds:
		if goos != "linux" {
			notOn("Linux")
			break
		}
		probeSystemdCreds(ctx, o, &opt)
	}
	return opt
}

func probeKeychain(ctx context.Context, o Options, opt *model.SecretsStoreOption) {
	if o.Keychain != "" {
		if _, err := os.Stat(o.Keychain); err != nil {
			opt.Available, opt.Reason = false, fmt.Sprintf("The keychain file %s does not open: %v.", o.Keychain, err)
			return
		}
		opt.Note = "A password item in the keychain " + o.Keychain + "."
		return
	}
	if _, real := o.Exec.(execRunner); real && testing.Testing() {
		opt.Available, opt.Reason = false, "Tests do not touch the default keychain."
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := o.Exec.Run(ctx, securityBin, []string{"default-keychain"}, nil)
	if err != nil || res.ExitCode != 0 {
		opt.Available = false
		opt.Reason = "The account that runs the relay has no default keychain (for example a launchd daemon without a login). Choose file."
		return
	}
	opt.Note = "A password item in the login keychain of the account that runs the relay."
}

// secretServiceReason checks for a session bus with a Secret Service, and
// tells why not. It asks only the bus, so nothing unlocks or prompts.
func secretServiceReason(ctx context.Context, o Options) string {
	if o.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" && o.Getenv("XDG_RUNTIME_DIR") == "" {
		return "The relay runs without a desktop session (no D-Bus session bus). Choose systemd-creds or file."
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return "The relay cannot reach a D-Bus session bus (it needs a desktop session). Choose systemd-creds or file."
	}
	defer conn.Close()
	var owned bool
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, ssDest).Store(&owned); err == nil && owned {
		return ""
	}
	var names []string
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.ListActivatableNames", 0).Store(&names); err == nil {
		for _, n := range names {
			if n == ssDest {
				return ""
			}
		}
	}
	return "The desktop session has no Secret Service (GNOME Keyring or KWallet). Choose systemd-creds or file."
}

func probeSystemdCreds(ctx context.Context, o Options, opt *model.SecretsStoreOption) {
	if wrapCredPath(o) != "" {
		opt.Note = "Sealed with the systemd credential " + WrapCredName + " that the relay unit loads."
		return
	}
	if _, err := o.Exec.LookPath(systemdCredsBin); err != nil {
		opt.Available, opt.Reason = false, "systemd-creds is not installed (it needs systemd 250 or later). Choose file."
		return
	}
	if geteuid() == 0 {
		opt.Note = "Encrypted by systemd with the TPM2 or the host key."
		return
	}
	v := systemdVersion(ctx, o.Exec)
	if v >= systemdUserCreds {
		opt.Note = "Encrypted by systemd for the account that runs the relay."
		return
	}
	opt.Available = false
	unit := relayUnit(o)
	if unit == "" {
		opt.Reason = fmt.Sprintf("The relay does not run as root, and systemd %d needs root to encrypt a credential. "+
			"Run the relay as a systemd service to use this store, or choose file.", v)
		return
	}
	opt.Reason = fmt.Sprintf("The relay service %s does not run as root, and systemd %d needs root to encrypt a credential. "+
		"Run the host steps one time, then check again.", unit, v)
	opt.HostSteps = hostSteps(unit)
}

// relayUnit is the systemd service of this process (from its cgroup), or
// "" when it does not run under systemd.
func relayUnit(o Options) string {
	if o.Getenv("INVOCATION_ID") == "" {
		return ""
	}
	raw, err := readCgroup()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		for p := parts[2]; p != "/" && p != "." && p != ""; p = path.Dir(p) {
			if b := path.Base(p); strings.HasSuffix(b, ".service") && validUnit(b) {
				return b
			}
		}
	}
	return ""
}

func validUnit(s string) bool {
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.-@:\\", c)) {
			return false
		}
	}
	return true
}

// hostSteps are the root commands that give the unit a wrap credential.
// The random passphrase goes through a pipe only: no file holds it in plain.
func hostSteps(unit string) *model.SecretsHostSteps {
	base := strings.TrimSuffix(unit, ".service")
	cred := "/etc/credstore.encrypted/" + base + "-secrets-wrap"
	dropin := "/etc/systemd/system/" + unit + ".d/knoll-secrets.conf"
	cmds := []string{
		"sudo install -d -m 0700 /etc/credstore.encrypted",
		"head -c 32 /dev/urandom | base64 | sudo systemd-creds encrypt --name=" + WrapCredName + " - " + cred,
		"sudo install -d /etc/systemd/system/" + unit + ".d",
		`printf '[Service]\nLoadCredentialEncrypted=` + WrapCredName + ":" + cred + `\n' | sudo tee ` + dropin + " >/dev/null",
		"sudo systemctl daemon-reload",
		"sudo systemctl restart " + unit,
	}
	return &model.SecretsHostSteps{
		Text: "Run these commands one time on the relay host. They make a random key, encrypt it with systemd " +
			"(TPM2 or the host key), and give it to the relay service. The relay restarts at the end. " +
			"If the relay has secrets and the store setting is auto, first choose the store that is in use now: " +
			"after the restart, auto picks systemd-creds, which has no key yet.",
		Commands: strings.Join(cmds, "\n"),
	}
}
