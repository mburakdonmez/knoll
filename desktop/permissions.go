//go:build desktop

package main

import (
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// windowPermissions are the web permissions of a window. The webviews give the names of the output devices of the
// computer (the Sound menu of a den) only to a page that may use the microphone.
//
// Only pages of the hub load in the windows: the app opens each window on the hub, and the UI sends each outside address
// to the browser (POST /api/v1/desktop/open-url). A hub page asks for the microphone only after a click. So macOS and
// Linux allow it. On macOS, WebKit then does not ask again at each page load, and macOS still asks one time for the app
// (NSMicrophoneUsageDescription). WebKitGTK cannot ask. On Windows, WebView2 asks one time for the address of the hub and
// remembers the answer. Without this map, Wails allows every permission there, the camera too. The clipboard stays
// allowed there, for the paste button of the secret editor.
func windowPermissions() map[application.PermissionType]application.Permission {
	microphone := application.PermissionAllow
	if runtime.GOOS == "windows" {
		microphone = application.PermissionDefault
	}
	return map[application.PermissionType]application.Permission{
		application.PermissionMicrophone:    microphone,
		application.PermissionClipboardRead: application.PermissionAllow,
	}
}
