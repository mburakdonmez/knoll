// Notch view: a non-activating panel at the MacBook notch with a web view for the expanded list.
#pragma once
#include <stdbool.h>

typedef struct {
	bool found;
	double fx, fy, fw, fh;  // screen frame
	double visibleTop;      // top of the area below the menu bar
	double safeTop;         // safeAreaInsets.top (0 without a notch)
	double lx, ly, lw, lh;  // auxiliaryTopLeftArea
	double rx, ry, rw, rh;  // auxiliaryTopRightArea
} KnollScreen;

typedef struct {
	double x, y, w, h;
} KnollBox;

// One state of the panel. panel is in screen coordinates; the boxes are from its top left corner.
typedef struct {
	KnollBox panel, count, glyph, web;
	double radius, fontSize;
	bool roundTop;
} KnollNotchFrame;

KnollScreen knollNotchScreen(void);
void knollNotchCreate(const char *url, bool hidden);
void knollNotchApply(KnollNotchFrame f, const char *count, bool dim, bool animate);
void knollNotchHide(void);
bool knollNotchOnScreen(void);
void knollNotchEval(const char *js);
void knollNotchSetKey(bool on);

// Test hooks (panel_test.go). They act only on a hidden panel.
#include <stdint.h>
bool knollNotchTestHasSession(void);
void knollNotchTestRunApp(void);
void knollNotchTestOnMain(uintptr_t handle);
void knollNotchTestPointer(int kind, double x, double y);
char *knollNotchTestEval(const char *js);
bool knollNotchTestSnapshot(const char *path);
bool knollNotchTestHandCursor(void);
bool knollNotchTestKeyOrActive(void);
bool knollNotchTestTracksMoves(void);
void knollNotchTestAppearance(int mode);
