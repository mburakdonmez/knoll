//go:build desktop && !darwin

package main

import "github.com/mburakdonmez/knoll/desktop/internal/launch"

// newNotchView: only macOS has the notch view.
func newNotchView(*desktop, *launch.Hub) *launch.NotchController { return nil }
