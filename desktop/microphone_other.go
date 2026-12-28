//go:build desktop && !darwin && !(linux && cgo && gtk3)

package main

import (
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// allowMicrophone: WebView2 on Windows asks the user for each address.
func allowMicrophone(string) bool { return runtime.GOOS == "windows" }

func watchMicrophone(*application.WebviewWindow) {}
