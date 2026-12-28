//go:build desktop

package main

import (
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// windowPermissions: the webviews name the output devices only to a page that may use the microphone. WebKit on macOS asks
// at each page load without Allow, WebKitGTK cannot ask, and WebView2 asks one time. Knoll does not use the camera.
func windowPermissions() map[application.PermissionType]application.Permission {
	microphone := application.PermissionAllow
	if runtime.GOOS == "windows" {
		microphone = application.PermissionDefault
	}
	return map[application.PermissionType]application.Permission{
		application.PermissionMicrophone:    microphone,
		application.PermissionCamera:        application.PermissionDeny,
		application.PermissionClipboardRead: application.PermissionAllow,
	}
}
