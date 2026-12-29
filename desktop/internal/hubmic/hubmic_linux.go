//go:build desktop && linux && cgo && gtk3

package hubmic

/*
#cgo pkg-config: gtk+-3.0 webkit2gtk-4.1
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#include <webkit2/webkit2.h>

static _Atomic(const char *) knoll_hub;

static void knoll_allow(const char *hub) { atomic_store(&knoll_hub, hub); }

// The address of the view is also the one of the next page while that page loads, and the one of a page in a sandbox.
// These pages do not get here: WebKit asks only when this address has the origin of the page that wants the microphone,
// and refuses by itself otherwise (decidePolicyForUserMediaPermissionRequest in UserMediaPermissionRequestManagerProxy.cpp).
static gboolean knoll_of_hub(WebKitWebView *view) {
	const char *hub = atomic_load(&knoll_hub), *uri = webkit_web_view_get_uri(view);
	if (hub == NULL || uri == NULL) return FALSE;
	WebKitSecurityOrigin *origin = webkit_security_origin_new_for_uri(uri);
	char *s = webkit_security_origin_to_string(origin);
	gboolean ok = s != NULL && strcmp(s, hub) == 0;
	g_free(s);
	webkit_security_origin_unref(origin);
	return ok;
}

static gboolean knoll_capture(WebKitWebView *view, WebKitPermissionRequest *request, gpointer data) {
	gboolean names = WEBKIT_IS_DEVICE_INFO_PERMISSION_REQUEST(request); // the names of the devices
	if (!names && !WEBKIT_IS_USER_MEDIA_PERMISSION_REQUEST(request)) return FALSE;
	gboolean sound = names || !webkit_user_media_permission_is_for_video_device(WEBKIT_USER_MEDIA_PERMISSION_REQUEST(request));
	if (sound && knoll_of_hub(view)) webkit_permission_request_allow(request);
	else webkit_permission_request_deny(request);
	return TRUE;
}

// It takes the place of the handler of Wails, which knows only the window. A view that Wails makes later has the handler
// of Wails until the next call, and that one denies.
static void knoll_attach(GtkWidget *w, gpointer data) {
	if (WEBKIT_IS_WEB_VIEW(w)) {
		guint ask = g_signal_lookup("permission-request", WEBKIT_TYPE_WEB_VIEW);
		g_signal_handlers_disconnect_matched(w, G_SIGNAL_MATCH_ID, ask, 0, NULL, NULL, NULL);
		g_signal_connect(w, "permission-request", G_CALLBACK(knoll_capture), NULL);
	} else if (GTK_IS_CONTAINER(w)) {
		gtk_container_forall(GTK_CONTAINER(w), knoll_attach, NULL);
	}
}

static void knoll_attach_window(void *window) { knoll_attach(GTK_WIDGET(window), NULL); }
*/
import "C"

import "unsafe"

// Allow permits the microphone to the pages of hub ("http://127.0.0.1:7777") in the windows of Attach. Call it one time.
func Allow(hub string) bool {
	C.knoll_allow(C.CString(origin(hub))) // the web views read the text until the end of the app
	return true
}

// Attach makes the web view in a GtkWindow ask this package. Call it on the main thread, after each page load.
func Attach(window unsafe.Pointer) {
	if window != nil {
		C.knoll_attach_window(window)
	}
}
