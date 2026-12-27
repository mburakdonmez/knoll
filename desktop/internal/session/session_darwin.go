//go:build darwin && cgo

// Package session tells a logout, restart or shutdown of the machine from a quit of the user.
package session

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit -framework Foundation
#import <AppKit/AppKit.h>
#include <stdbool.h>

static bool knollSessionEnds(void) {
	NSAppleEventDescriptor *ev = [[NSAppleEventManager sharedAppleEventManager] currentAppleEvent];
	if (ev == nil || [ev eventClass] != kCoreEventClass || [ev eventID] != kAEQuitApplication) {
		return false;
	}
	return [ev attributeDescriptorForKeyword:kAEQuitReason] != nil || [ev paramDescriptorForKeyword:kAEQuitReason] != nil;
}
*/
import "C"

// Ends reports whether the current Apple event is a quit with a reason: macOS sends one at a logout, restart or
// shutdown. The Dock and other apps send no reason. Call it on the main thread.
func Ends() bool { return bool(C.knollSessionEnds()) }
