//go:build !linux

package engine

// gvisorRoot is nil: only the Docker Engine driver on Linux needs root.
var gvisorRoot GVisorRoot
