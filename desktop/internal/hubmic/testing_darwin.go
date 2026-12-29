//go:build darwin && cgo

package hubmic

// Helpers for hubmic_test.go: a test file cannot use cgo.

/*
#include <stdlib.h>
#import <WebKit/WebKit.h>
#import <objc/runtime.h>

@interface KnollTestOrigin : NSObject
@property(copy) NSString *protocol;
@property(copy) NSString *host;
@property NSInteger port;
@property(retain) KnollTestOrigin *securityOrigin;
@end
@implementation KnollTestOrigin
@end

static KnollTestOrigin *knollTestOrigin(const char *url) {
	NSURLComponents *u = [NSURLComponents componentsWithString:[NSString stringWithUTF8String:url]];
	KnollTestOrigin *o = [KnollTestOrigin new];
	o.protocol = u.scheme;
	o.host = u.host;
	o.port = u.port.integerValue;
	return o;
}

// Asks the window delegate of Wails as WebKit does. -1: it does not answer.
static int knollTestAsk(const char *page, const char *frame, int type) {
	__block int got = -1;
	if (@available(macOS 12.0, *)) {
		id delegate = [objc_getClass("WebviewWindowDelegate") alloc];
		KnollTestOrigin *inFrame = [KnollTestOrigin new];
		inFrame.securityOrigin = knollTestOrigin(frame);
		[delegate webView:(WKWebView *)[NSObject new]
			requestMediaCapturePermissionForOrigin:(WKSecurityOrigin *)knollTestOrigin(page)
			initiatedByFrame:(WKFrameInfo *)inFrame
			type:(WKMediaCaptureType)type
			decisionHandler:^(WKPermissionDecision d) { got = (int)d; }];
	}
	return got;
}
*/
import "C"

import "unsafe"

// testAsk returns the WKPermissionDecision for a page and the frame in it that asks. what is a WKMediaCaptureType.
func testAsk(page, frame string, what int) int {
	p, f := C.CString(page), C.CString(frame)
	defer C.free(unsafe.Pointer(p))
	defer C.free(unsafe.Pointer(f))
	return int(C.knollTestAsk(p, f, C.int(what)))
}
