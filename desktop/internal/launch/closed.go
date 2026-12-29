package launch

// closedJS tells a page that the user closed its window. The window can only hide, and its page then goes on without a
// pagehide event. The microphone of the user ends on this event (ui/src/lib/microphone.ts, WINDOW_CLOSED).
const closedJS = `window.dispatchEvent(new Event("knoll:window-closed"))`

// PageWindow is what TellClosed needs of a window of Wails.
type PageWindow interface {
	HandleMessage(message string)
	ExecJS(js string)
}

// TellClosed sends closedJS to the page of w. Call it before the window hides or closes.
func TellClosed(w PageWindow) {
	// Wails keeps each script until the page says that it has the runtime of Wails. A page of the hub has no such runtime
	// and never says it.
	w.HandleMessage("wails:runtime:ready")
	w.ExecJS(closedJS)
}
