package autostart

import (
	"bytes"
	"encoding/xml"
	"errors"
	"path"
	"path/filepath"
	"strings"
)

// LoginItem is SMAppService.mainApp (macOS 13 and later).
type LoginItem interface {
	Status() (LoginItemStatus, error)
	Register() error
	Unregister() error
	OpenSettings() error // System Settings → General → Login Items
}

// LoginItemStatus is SMAppServiceStatus.
type LoginItemStatus int

// Values of SMAppServiceStatus.
const (
	LoginItemNotRegistered    LoginItemStatus = 0
	LoginItemEnabled          LoginItemStatus = 1
	LoginItemRequiresApproval LoginItemStatus = 2
	LoginItemNotFound         LoginItemStatus = 3
)

// LaunchAgentLabel is the label of the LaunchAgent that starts the app on macOS 11 and 12.
// `knoll serve` installed by install.sh uses com.mburakdonmez.knoll.serve.
const LaunchAgentLabel = "com.mburakdonmez.knoll.login"

const (
	loginItemsEntry = "System Settings → General → Login Items"
	launchAgentMark = "<!-- Written by the Knoll app (start_at_login). Knoll removes it when the setting is off. -->"
)

var errNoLoginItems = errors.New("only macOS 13 and later have Login Items in System Settings")

func applyDarwin(o Options, enabled bool) Status {
	bundle := appBundle(o.Exe)
	if bundle == "" {
		return Status{State: StateUnsupported, Command: o.Exe,
			Message: "Only Knoll.app can start at login. This copy of Knoll runs outside an app bundle."}
	}
	agent := launchAgentPath(o.Home)
	if o.LoginItem == nil {
		return applyLaunchAgent(o, agent, enabled)
	}
	// After an upgrade from macOS 12, the LaunchAgent would start a second copy.
	if _, err := syncFile(agent, "", ownLaunchAgent, nil, false); err != nil {
		return errorStatus(agent, err)
	}
	li := o.LoginItem
	s, err := li.Status()
	if err != nil {
		return errorStatus(loginItemsEntry, err)
	}
	switch {
	case enabled && (s == LoginItemNotRegistered || s == LoginItemNotFound):
		if rerr := li.Register(); rerr != nil {
			if s, err = li.Status(); err != nil || s != LoginItemRequiresApproval {
				return errorStatus(loginItemsEntry, rerr)
			}
		}
	case !enabled && (s == LoginItemEnabled || s == LoginItemRequiresApproval):
		if err := li.Unregister(); err != nil {
			return errorStatus(loginItemsEntry, err)
		}
	default:
		return loginItemStatus(s, enabled, bundle)
	}
	if s, err = li.Status(); err != nil {
		return errorStatus(loginItemsEntry, err)
	}
	return loginItemStatus(s, enabled, bundle)
}

func loginItemStatus(s LoginItemStatus, enabled bool, bundle string) Status {
	switch {
	case s == LoginItemEnabled:
		return Status{State: StateOn, Entry: loginItemsEntry, Command: bundle, Message: "Knoll starts when you log in."}
	case s == LoginItemRequiresApproval:
		return Status{State: StateApproval, Entry: loginItemsEntry, Command: bundle, OpenSettings: true,
			Message: "Allow Knoll in System Settings → General → Login Items."}
	case enabled:
		return Status{State: StateError, Entry: loginItemsEntry, Command: bundle, OpenSettings: true,
			Message: "macOS did not add Knoll to the login items. Add Knoll in System Settings → General → Login Items."}
	}
	return offStatus()
}

// appBundle is the Knoll.app of exe (…/Knoll.app/Contents/MacOS/Knoll), or "". A macOS path
// has slashes on every OS (the tests run on Windows too).
func appBundle(exe string) string {
	macOS := path.Dir(exe)
	contents := path.Dir(macOS)
	bundle := path.Dir(contents)
	if path.Base(macOS) != "MacOS" || path.Base(contents) != "Contents" || !strings.HasSuffix(bundle, ".app") {
		return ""
	}
	return bundle
}

func launchAgentPath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", LaunchAgentLabel+".plist")
}

func ownLaunchAgent(b []byte) bool { return bytes.Contains(b, []byte(launchAgentMark)) }

// applyLaunchAgent is the login entry of macOS 11 and 12. launchd reads it at the next login.
func applyLaunchAgent(o Options, path string, enabled bool) Status {
	state, err := syncFile(path, launchAgent(o.Exe), ownLaunchAgent, nil, enabled)
	if err != nil {
		return errorStatus(path, err)
	}
	st := Status{State: state, Entry: path, Command: o.Exe + " " + BackgroundFlag}
	switch state {
	case StateOn:
		st.Message = "Knoll starts when you log in."
	case StateConflict:
		st.Message = "A LaunchAgent that Knoll did not write uses this name. Knoll does not change it. Remove it to let Knoll add its own."
	default:
		return offStatus()
	}
	return st
}

func launchAgent(exe string) string {
	var esc bytes.Buffer
	xml.EscapeText(&esc, []byte(exe))
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
` + launchAgentMark + `
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + LaunchAgentLabel + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + esc.String() + `</string>
		<string>` + BackgroundFlag + `</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>LimitLoadToSessionType</key>
	<string>Aqua</string>
	<key>ProcessType</key>
	<string>Interactive</string>
</dict>
</plist>
`
}
