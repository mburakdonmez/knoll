//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <QuartzCore/QuartzCore.h>
#import <WebKit/WebKit.h>
#include <dlfcn.h>
#include "panel_darwin.h"

extern void knollNotchMouse(bool inside);
extern void knollNotchBandClicked(void);
extern void knollNotchMessage(char *json);

static BOOL allowKey = NO; // only while the delete confirm in the list is open

@interface KnollNotchPanel : NSPanel
@end
@implementation KnollNotchPanel
- (BOOL)canBecomeKeyWindow { return allowKey; }
- (BOOL)canBecomeMainWindow { return NO; }
@end

static void pointerAt(NSPoint inWindow);
static void pointerGone(void);

// Root view: black, round corners, reports the pointer over the whole panel.
// It also tracks moves while the panel is not key: WebKit gets none then.
@interface KnollNotchRoot : NSView
@end
@implementation KnollNotchRoot
- (BOOL)acceptsFirstMouse:(NSEvent *)event { return YES; }
- (void)updateTrackingAreas {
	[super updateTrackingAreas];
	if (self.trackingAreas.count == 0) {
		NSTrackingArea *area = [[NSTrackingArea alloc] initWithRect:NSZeroRect
		                                                    options:NSTrackingMouseEnteredAndExited | NSTrackingMouseMoved | NSTrackingActiveAlways | NSTrackingInVisibleRect
		                                                      owner:self
		                                                   userInfo:nil];
		[self addTrackingArea:area];
		[area release];
	}
}
- (void)mouseEntered:(NSEvent *)event {
	knollNotchMouse(true);
	pointerAt(event.locationInWindow);
}
- (void)mouseMoved:(NSEvent *)event { pointerAt(event.locationInWindow); }
- (void)mouseExited:(NSEvent *)event {
	knollNotchMouse(false);
	pointerGone();
}
@end

// Flipped container: subviews keep their place from the top while the panel grows down.
@interface KnollNotchBody : NSView
@end
@implementation KnollNotchBody
- (BOOL)isFlipped { return YES; }
- (BOOL)acceptsFirstMouse:(NSEvent *)event { return YES; }
- (void)mouseUp:(NSEvent *)event { knollNotchBandClicked(); }
@end

// Clicks reach the list at once, although the panel is not key.
@interface KnollNotchWeb : WKWebView
@end
@implementation KnollNotchWeb
- (BOOL)acceptsFirstMouse:(NSEvent *)event { return YES; }
@end

@interface KnollNotchMessages : NSObject <WKScriptMessageHandler>
@end
@implementation KnollNotchMessages
- (void)userContentController:(WKUserContentController *)controller didReceiveScriptMessage:(WKScriptMessage *)message {
	if (![NSJSONSerialization isValidJSONObject:message.body]) {
		return;
	}
	NSData *data = [NSJSONSerialization dataWithJSONObject:message.body options:0 error:nil];
	if (data == nil) {
		return;
	}
	NSString *s = [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
	knollNotchMessage((char *)s.UTF8String);
	[s release];
}
@end

static KnollNotchPanel *panel;
static KnollNotchRoot *root;
static KnollNotchBody *body;
static NSTextField *countField;
static NSImageView *glyphView;
static KnollNotchWeb *web;
static bool hiddenMode;
static CGFloat glyphSize;
static BOOL handCursor;    // the panel shows the pointing hand
static BOOL pointerInWeb;  // the pointer is over the list
static NSPoint lastPointer; // in page coordinates

// A background app may set the cursor only with this window server property; there is no public API.
static void allowCursorInBackground(void) {
	int (*connection)(void) = dlsym(RTLD_DEFAULT, "_CGSDefaultConnection");
	int (*setProperty)(int, int, CFStringRef, CFTypeRef) = dlsym(RTLD_DEFAULT, "CGSSetConnectionProperty");
	if (connection != NULL && setProperty != NULL) {
		setProperty(connection(), connection(), CFSTR("SetsCursorInBackground"), kCFBooleanTrue);
	}
}

// A hidden test run only notes the cursor: it must not change the one on the screen.
static void showHand(BOOL on) {
	if (on == handCursor) {
		return;
	}
	handCursor = on;
	if (!hiddenMode) {
		[(on ? [NSCursor pointingHandCursor] : [NSCursor arrowCursor]) set];
	}
}

// WebKit drops mouse moves while the panel is not key: window.__notchPointer
// (ui/src/notch/pointer.ts) marks the hovered element and gives its CSS cursor.
static void pointerAt(NSPoint inWindow) {
	if (web == nil) {
		return;
	}
	NSPoint p = [web convertPoint:inWindow fromView:nil]; // the web view is flipped: page coordinates
	if (web.hidden || ![web mouse:p inRect:web.bounds]) {
		pointerGone();
		return;
	}
	if (pointerInWeb && NSEqualPoints(p, lastPointer)) {
		return; // the same move, from the tracking area and from the web view
	}
	pointerInWeb = YES;
	lastPointer = p;
	NSString *js = [NSString stringWithFormat:@"window.__notchPointer ? window.__notchPointer(%g, %g) : ''", p.x, p.y];
	[web evaluateJavaScript:js completionHandler:^(id cursor, NSError *error) {
		if (pointerInWeb) {
			showHand([cursor isKindOfClass:[NSString class]] && [cursor isEqualToString:@"pointer"]);
		}
	}];
}

static void pointerGone(void) {
	if (!pointerInWeb) {
		return;
	}
	pointerInWeb = NO;
	[web evaluateJavaScript:@"window.__notchPointer && window.__notchPointer(null)" completionHandler:nil];
	showHand(NO);
}

// A hidden test run keeps the panel ordered in, transparent and far off the screen.
static const CGFloat hiddenOffset = -20000;

// The built-in display (it has the notch); else the display with the menu bar.
KnollScreen knollNotchScreen(void) {
	KnollScreen s = {0};
	NSScreen *chosen = nil;
	for (NSScreen *screen in [NSScreen screens]) {
		NSNumber *number = screen.deviceDescription[@"NSScreenNumber"];
		if (number != nil && CGDisplayIsBuiltin([number unsignedIntValue])) {
			chosen = screen;
			break;
		}
	}
	if (chosen == nil) {
		chosen = [NSScreen screens].firstObject;
	}
	if (chosen == nil) {
		return s;
	}
	s.found = true;
	NSRect f = chosen.frame;
	s.fx = f.origin.x; s.fy = f.origin.y; s.fw = f.size.width; s.fh = f.size.height;
	s.visibleTop = NSMaxY(chosen.visibleFrame);
	if (@available(macOS 12.0, *)) {
		s.safeTop = chosen.safeAreaInsets.top;
		NSRect l = chosen.auxiliaryTopLeftArea;
		NSRect r = chosen.auxiliaryTopRightArea;
		s.lx = l.origin.x; s.ly = l.origin.y; s.lw = l.size.width; s.lh = l.size.height;
		s.rx = r.origin.x; s.ry = r.origin.y; s.rw = r.size.width; s.rh = r.size.height;
	}
	return s;
}

// The den glyph: a mound with an arched entrance.
static NSImage *denGlyph(CGFloat size) {
	return [NSImage imageWithSize:NSMakeSize(size, size) flipped:NO drawingHandler:^BOOL(NSRect rect) {
		CGFloat w = rect.size.width;
		CGFloat base = w * 0.18;
		NSBezierPath *path = [NSBezierPath bezierPath];
		path.windingRule = NSWindingRuleEvenOdd;
		[path appendBezierPathWithArcWithCenter:NSMakePoint(w / 2, base) radius:w / 2 startAngle:0 endAngle:180];
		[path closePath];
		[path appendBezierPathWithArcWithCenter:NSMakePoint(w / 2, base) radius:w * 0.2 startAngle:0 endAngle:180];
		[path closePath];
		[[NSColor whiteColor] setFill];
		[path fill];
		return YES;
	}];
}

static NSRect boxRect(KnollBox b) { return NSMakeRect(b.x, b.y, b.w, b.h); }

void knollNotchCreate(const char *url, bool hidden) {
	if (panel != nil) {
		return;
	}
	hiddenMode = hidden;
	NSRect start = NSMakeRect(0, hidden ? hiddenOffset : 0, 10, 10);
	panel = [[KnollNotchPanel alloc] initWithContentRect:start
	                                            styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
	                                              backing:NSBackingStoreBuffered
	                                                defer:NO];
	panel.level = NSMainMenuWindowLevel + 2;
	panel.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces |
	                           NSWindowCollectionBehaviorFullScreenAuxiliary |
	                           NSWindowCollectionBehaviorStationary |
	                           NSWindowCollectionBehaviorIgnoresCycle;
	panel.opaque = NO;
	panel.backgroundColor = [NSColor clearColor];
	panel.hasShadow = NO;
	panel.hidesOnDeactivate = NO;
	panel.becomesKeyOnlyIfNeeded = YES;
	panel.releasedWhenClosed = NO;
	panel.animationBehavior = NSWindowAnimationBehaviorNone; // show and hide at once, without the fade
	panel.acceptsMouseMovedEvents = YES;
	panel.alphaValue = hidden ? 0 : 1;
	if (!hidden) {
		allowCursorInBackground();
	}

	root = [[KnollNotchRoot alloc] initWithFrame:NSMakeRect(0, 0, 10, 10)];
	root.wantsLayer = YES;
	root.layer.backgroundColor = [NSColor blackColor].CGColor;
	root.layer.masksToBounds = YES;
	root.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;

	body = [[KnollNotchBody alloc] initWithFrame:root.bounds];
	body.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
	[root addSubview:body];

	countField = [[NSTextField labelWithString:@"0"] retain];
	countField.alignment = NSTextAlignmentRight;
	countField.textColor = [NSColor whiteColor];
	countField.lineBreakMode = NSLineBreakByClipping;
	glyphView = [[NSImageView alloc] initWithFrame:NSZeroRect];
	glyphView.imageScaling = NSImageScaleProportionallyUpOrDown;
	[body addSubview:glyphView];
	[body addSubview:countField];

	WKWebViewConfiguration *config = [[WKWebViewConfiguration alloc] init];
	KnollNotchMessages *handler = [[KnollNotchMessages alloc] init];
	[config.userContentController addScriptMessageHandler:handler name:@"knollNotch"];
	[handler release];
	if (@available(macOS 14.0, *)) {
		// Timers keep running while the panel is collapsed or off the screen; the page itself stops its refresh then.
		config.preferences.inactiveSchedulingPolicy = WKInactiveSchedulingPolicyNone;
	}
	web = [[KnollNotchWeb alloc] initWithFrame:NSMakeRect(0, 0, 400, 100) configuration:config];
	[config release];
	[web setValue:@NO forKey:@"drawsBackground"];
	web.autoresizingMask = NSViewNotSizable;
	[body addSubview:web];
	[web loadRequest:[NSURLRequest requestWithURL:[NSURL URLWithString:[NSString stringWithUTF8String:url]]]];

	panel.contentView = root;
}

// Post an empty event: AppKit commits window changes made outside an event
// only when its event loop turns, which without input can take until the next mouse move.
static void flush(void) {
	[panel displayIfNeeded];
	[CATransaction flush];
	NSEvent *e = [NSEvent otherEventWithType:NSEventTypeApplicationDefined location:NSZeroPoint modifierFlags:0
	                               timestamp:0 windowNumber:0 context:nil subtype:0 data1:0 data2:0];
	[NSApp postEvent:e atStart:NO];
}

void knollNotchApply(KnollNotchFrame f, const char *count, bool dim, bool animate) {
	if (panel == nil) {
		return;
	}
	NSRect frame = boxRect(f.panel);
	if (hiddenMode) {
		frame.origin.y += hiddenOffset;
	}
	root.layer.cornerRadius = f.radius;
	root.layer.maskedCorners = f.roundTop ? (kCALayerMinXMinYCorner | kCALayerMaxXMinYCorner | kCALayerMinXMaxYCorner | kCALayerMaxXMaxYCorner)
	                                      : (kCALayerMinXMinYCorner | kCALayerMaxXMinYCorner); // bottom corners

	NSFont *font = [NSFont monospacedDigitSystemFontOfSize:f.fontSize weight:NSFontWeightBold];
	countField.font = font;
	countField.stringValue = [NSString stringWithUTF8String:count];
	countField.textColor = [NSColor colorWithWhite:1 alpha:dim ? 0.55 : 1];
	CGFloat lineHeight = ceil(font.ascender - font.descender + font.leading);
	// Wider to the left: the label keeps a small inset, the right edge stays put.
	NSRect countRect = NSMakeRect(f.count.x - 8, f.count.y + (f.count.h - lineHeight) / 2, f.count.w + 10, lineHeight);
	glyphView.hidden = f.glyph.w <= 0;
	if (f.glyph.w > 0 && f.glyph.w != glyphSize) {
		glyphSize = f.glyph.w;
		glyphView.image = denGlyph(glyphSize);
	}
	glyphView.alphaValue = dim ? 0.55 : 0.9;
	NSRect glyphRect = boxRect(f.glyph);
	NSRect webRect = boxRect(f.web);

	if (animate && !hiddenMode && panel.isVisible) {
		[NSAnimationContext runAnimationGroup:^(NSAnimationContext *ctx) {
			ctx.duration = 0.18;
			ctx.timingFunction = [CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionEaseOut];
			ctx.allowsImplicitAnimation = YES;
			[[panel animator] setFrame:frame display:YES];
			[[countField animator] setFrame:countRect];
			[[glyphView animator] setFrame:glyphRect];
			[[web animator] setFrame:webRect];
		} completionHandler:nil];
	} else {
		[panel setFrame:frame display:YES];
		countField.frame = countRect;
		glyphView.frame = glyphRect;
		web.frame = webRect;
	}
	if (!panel.isVisible) {
		[panel orderFrontRegardless];
	}
	flush();
}

void knollNotchHide(void) {
	if (panel == nil) {
		return;
	}
	if (panel.isKeyWindow) {
		[panel resignKeyWindow];
	}
	allowKey = NO;
	pointerGone();
	[panel orderOut:nil];
	flush();
}

// What the window server shows: the panel is ordered in (on screen, or off it in a hidden test run).
bool knollNotchOnScreen(void) {
	if (panel == nil || panel.windowNumber <= 0) {
		return false;
	}
	CFArrayRef list = CGWindowListCopyWindowInfo(kCGWindowListOptionIncludingWindow, (CGWindowID)panel.windowNumber);
	bool on = false;
	if (list != NULL) {
		if (CFArrayGetCount(list) > 0) {
			NSDictionary *info = (NSDictionary *)CFArrayGetValueAtIndex(list, 0);
			on = [info[(NSString *)kCGWindowIsOnscreen] boolValue];
		}
		CFRelease(list);
	}
	return on;
}

void knollNotchEval(const char *js) {
	if (web == nil) {
		return;
	}
	[web evaluateJavaScript:[NSString stringWithUTF8String:js] completionHandler:nil];
}

// The panel takes the keyboard (without activating the app) only for the delete confirm;
// afterwards the app that had it gets it back.
void knollNotchSetKey(bool on) {
	static NSRunningApplication *previous;
	if (panel == nil) {
		return;
	}
	allowKey = on;
	if (on) {
		[previous release];
		previous = [[NSWorkspace sharedWorkspace].frontmostApplication retain];
		[panel makeKeyWindow];
		[panel makeFirstResponder:web];
		return;
	}
	if (panel.isKeyWindow) {
		[panel resignKeyWindow];
		if (previous != nil && ![previous isEqual:[NSRunningApplication currentApplication]]) {
			[previous activateWithOptions:0];
		}
	}
	[previous release];
	previous = nil;
}

// Test hooks (panel_test.go). They act only on a hidden panel.

extern void knollNotchTestMain(uintptr_t handle);

bool knollNotchTestHasSession(void) {
	CFDictionaryRef session = CGSessionCopyCurrentDictionary();
	if (session == NULL) {
		return false;
	}
	CFRelease(session);
	return true;
}

void knollNotchTestRunApp(void) {
	[NSApplication sharedApplication];
	[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
	[NSApp run];
}

static void testMain(void *handle) { knollNotchTestMain((uintptr_t)handle); }

void knollNotchTestOnMain(uintptr_t handle) { dispatch_async_f(dispatch_get_main_queue(), (void *)handle, testMain); }

// kind 0 moves the pointer, 1 presses, 2 releases the button; x and y are page coordinates.
void knollNotchTestPointer(int kind, double x, double y) {
	if (!hiddenMode || web == nil) {
		return;
	}
	static const NSEventType types[] = {NSEventTypeMouseMoved, NSEventTypeLeftMouseDown, NSEventTypeLeftMouseUp};
	NSPoint at = [web convertPoint:NSMakePoint(x, y) toView:nil];
	NSEvent *e = [NSEvent mouseEventWithType:types[kind] location:at modifierFlags:0 timestamp:[NSProcessInfo processInfo].systemUptime
	                            windowNumber:panel.windowNumber context:nil eventNumber:0 clickCount:kind == 0 ? 0 : 1 pressure:kind == 1 ? 1 : 0];
	[panel sendEvent:e];
}

static BOOL spinUntil(BOOL *done) {
	NSDate *limit = [NSDate dateWithTimeIntervalSinceNow:10];
	while (!*done && [limit timeIntervalSinceNow] > 0) {
		[[NSRunLoop currentRunLoop] runMode:NSDefaultRunLoopMode beforeDate:[NSDate dateWithTimeIntervalSinceNow:0.01]];
	}
	return *done;
}

char *knollNotchTestEval(const char *js) {
	if (!hiddenMode || web == nil) {
		return strdup("error: no hidden panel");
	}
	__block BOOL done = NO;
	__block NSString *out = nil;
	[web evaluateJavaScript:[NSString stringWithUTF8String:js] completionHandler:^(id result, NSError *error) {
		out = [(error != nil ? [@"error: " stringByAppendingString:error.localizedDescription] : [NSString stringWithFormat:@"%@", result]) retain];
		done = YES;
	}];
	if (!spinUntil(&done)) {
		return strdup("error: timeout");
	}
	char *s = strdup(out.UTF8String);
	[out release];
	return s;
}

bool knollNotchTestSnapshot(const char *path) {
	if (!hiddenMode || web == nil) {
		return false;
	}
	__block BOOL done = NO;
	__block BOOL ok = NO;
	NSString *file = [NSString stringWithUTF8String:path];
	[web takeSnapshotWithConfiguration:nil completionHandler:^(NSImage *image, NSError *error) {
		CGImageRef cg = [image CGImageForProposedRect:NULL context:nil hints:nil];
		if (cg != NULL) {
			NSBitmapImageRep *rep = [[NSBitmapImageRep alloc] initWithCGImage:cg];
			ok = [[rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}] writeToFile:file atomically:YES];
			[rep release];
		}
		done = YES;
	}];
	return spinUntil(&done) && ok;
}

bool knollNotchTestHandCursor(void) { return handCursor; }

bool knollNotchTestKeyOrActive(void) { return panel.isKeyWindow || NSApp.isActive; }

bool knollNotchTestTracksMoves(void) {
	NSTrackingAreaOptions want = NSTrackingMouseMoved | NSTrackingActiveAlways;
	for (NSTrackingArea *area in root.trackingAreas) {
		if ((area.options & want) == want && area.owner == root) {
			return true;
		}
	}
	return false;
}

// mode 0 follows the system, 1 is light, 2 is dark.
void knollNotchTestAppearance(int mode) {
	if (!hiddenMode || panel == nil) {
		return;
	}
	panel.appearance = mode == 0 ? nil : [NSAppearance appearanceNamed:mode == 2 ? NSAppearanceNameDarkAqua : NSAppearanceNameAqua];
}
