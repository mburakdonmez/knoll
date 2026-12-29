// Package launch holds the parts of the desktop app that do not need a GUI
// toolkit: log file, attach to a running server, hub status, notch layout.
package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// MaxLogSize is the size at which OpenLog moves desktop.log to desktop.log.1.
const MaxLogSize = 10 << 20

// OpenLog opens $home/logs/desktop.log for appending. A file at or over
// MaxLogSize is first renamed to desktop.log.1, replacing the old backup.
func OpenLog(home string) (*os.File, error) {
	dir := filepath.Join(home, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "desktop.log")
	if st, err := os.Stat(path); err == nil && st.Size() >= MaxLogSize {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// LoopbackURL turns a listen address into the base URL a local client
// dials. Wildcard and empty hosts map to 127.0.0.1.
func LoopbackURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("listen address %q: %w", listen, err)
	}
	if port == "" || port == "0" {
		return "", fmt.Errorf("listen address %q has no fixed port", listen)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// WindowURL is page ("/", "/profiles?add=1", "/settings#updates") in the app window. shell=desktop and os mark the desktop app;
// the UI reads the token from the fragment once, so it never reaches a server log.
func WindowURL(base, token, goos, page string) string {
	page, section, _ := strings.Cut(page, "#")
	path, rawQuery, _ := strings.Cut(page, "?")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	q, _ := url.ParseQuery(rawQuery)
	q.Set("shell", "desktop")
	q.Set("os", goos)
	if section != "" {
		section += "&"
	}
	return strings.TrimRight(base, "/") + path + "?" + q.Encode() + "#" + section + "token=" + url.QueryEscape(token)
}

// BannerJS returns a script that puts label as the first line of the page,
// once per page load. Test runs use it to mark every window they open.
func BannerJS(label string) string {
	text, _ := json.Marshal(label)
	return `(function () {
  if (!document.body || document.getElementById("knoll-label")) return;
  var d = document.createElement("div");
  d.id = "knoll-label";
  d.textContent = ` + string(text) + `;
  d.style.cssText = "position:relative;z-index:2147483647;background:#b3261e;color:#fff;font:600 14px/1.5 sans-serif;padding:6px 12px;text-align:center";
  document.body.prepend(d);
})();`
}

// ReadToken reads $home/local-token.
func ReadToken(home string) (string, error) {
	b, err := os.ReadFile(filepath.Join(home, "local-token"))
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", errors.New("local-token is empty")
	}
	return t, nil
}
