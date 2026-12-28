//go:build desktop

package main

import (
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// windowPermissions are the answers of Wails, for each page in a window. The pages of the hub get the microphone from
// package hubmic, which knows the page. On Windows, WebView2 asks the user one time for each address. The web views name
// the sound devices only to a page that may use the microphone. Knoll does not use the camera.
func windowPermissions() map[application.PermissionType]application.Permission {
	microphone := application.PermissionDeny
	if runtime.GOOS == "windows" {
		microphone = application.PermissionDefault
	}
	return map[application.PermissionType]application.Permission{
		application.PermissionMicrophone:    microphone,
		application.PermissionCamera:        application.PermissionDeny,
		application.PermissionClipboardRead: application.PermissionAllow,
	}
}
