//go:build darwin && cgo

package hubmic

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation -framework WebKit
#include <stdatomic.h>
#include <stdbool.h>
#include <stdlib.h>
#import <WebKit/WebKit.h>
#import <objc/runtime.h>

static _Atomic(const char *) knollHub;

static bool knollOfHub(WKSecurityOrigin *o) {
	const char *hub = atomic_load(&knollHub);
	NSString *s = [NSString stringWithFormat:@"%@://%@", o.protocol, o.host];
	if (o.port != 0) s = [s stringByAppendingFormat:@":%ld", (long)o.port]; // 0: the usual port of the protocol
	return hub != NULL && strcmp(s.UTF8String, hub) == 0;
}

API_AVAILABLE(macos(12.0))
static void knollCapture(id self, SEL cmd, WKWebView *view, WKSecurityOrigin *page, WKFrameInfo *frame,
		WKMediaCaptureType type, void (^answer)(WKPermissionDecision)) {
	bool ok = type == WKMediaCaptureTypeMicrophone && knollOfHub(page) && knollOfHub(frame.securityOrigin);
	answer(ok ? WKPermissionDecisionGrant : WKPermissionDecisionDeny);
}

// It replaces the answer of the window delegate of Wails, which knows only the window.
static bool knollAllow(const char *hub) {
	if (@available(macOS 12.0, *)) {
		SEL ask = @selector(webView:requestMediaCapturePermissionForOrigin:initiatedByFrame:type:decisionHandler:);
		Method m = class_getInstanceMethod(objc_getClass("WebviewWindowDelegate"), ask);
		if (m == NULL) return false;
		atomic_store(&knollHub, hub);
		method_setImplementation(m, (IMP)knollCapture);
		return true;
	}
	return false;
}
*/
import "C"

// Allow permits the microphone to the pages of hub ("http://127.0.0.1:7777"). It reports whether that works on this
// system. Call it one time.
func Allow(hub string) bool {
	return bool(C.knollAllow(C.CString(origin(hub)))) // the web views read the text until the end of the app
}
