let byHistory = false
// Capture: before the router renders the new address.
window.addEventListener('popstate', () => (byHistory = true), true)
// wouter sends these events when the app navigates.
for (const type of ['pushState', 'replaceState']) window.addEventListener(type, () => (byHistory = false), true)

/** True when Back or Forward opened the current address, false after a page load or a link. */
export const openedByHistory = () => byHistory

/** Sends the browser to another origin. Tests replace go. */
export const routeNavigation = { go: (url: string) => window.location.assign(url) }
