// Package hubmic gives the microphone to the pages of the hub in the app windows, and to no other page.
//
// Wails has one permission for each window. So the windows of macOS and Linux deny the microphone, and this package
// answers the question of the web view for the pages of the hub. When it cannot, the microphone stays denied. WebView2
// on Windows and WebKit on macOS 11 ask the user, so they need nothing.
package hubmic

import "strings"

// origin is the address of the hub as WebKit writes it: in small letters, and without the port 80.
func origin(hub string) string { return strings.TrimSuffix(strings.ToLower(hub), ":80") }
