//go:build desktop && darwin

package main

import (
	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/mburakdonmez/knoll/desktop/internal/hubmic"
)

func allowMicrophone(hub string) bool { return hubmic.Allow(hub) }

func watchMicrophone(*application.WebviewWindow) {}
