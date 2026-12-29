# Knoll desktop app

The desktop app runs the Knoll server inside its own process and shows the local UI in a native window. It adds a tray (menu bar) icon and, on macOS, the notch view.

## What it does

- Starts the server with `server.ConfigFromEnv()` and `server.Start(ctx, cfg)`. The same environment variables and `$KNOLL_HOME/config.json` apply as for `knoll serve`.
- Before it starts a server, the app looks for one that runs with the same `KNOLL_HOME`, for example a `knoll serve`, and attaches to it. It looks again when its own server cannot start. It uses `$KNOLL_HOME/local-token` and does not stop that server on quit. That server does not have the `/api/v1/desktop/` endpoints, so the app opens a front (`launch.ServeFront`): a listener on `127.0.0.1`, on the port of the server + 1 or a free one. The front serves these endpoints and passes everything else to the server. All windows and `launch.Hub` use the front.
- macOS: while the launchd service `com.mburakdonmez.knoll.serve` is installed with the same home (`internal/launchd`), the app waits for it (`launch.ServiceWait`). The startup page and the tray say so. When launchd has the job, the wait has no end, and after 60 s the page also says what to do. When launchd does not have the job for 15 s, the app runs the server itself, but only when `config.json` has the options of the service. Else it goes on waiting, and the page names the options. An attached app never starts a server: when the service is removed, the user quits Knoll and opens it again.
- The app holds a lock on `$KNOLL_HOME/desktop.lock` from its start to its end. `knoll move-server --to app` changes nothing while an app has it.
- `POST /api/v1/desktop/quit` quits the app without a question, for `knoll move-server`.
- The endpoints of the window are the fields of `launch.WindowHandlers`, and `Routes` is their only table. The in-process server and the front both use it.
- Opens `LocalURL()/?shell=desktop&os=<goos>#token=<LocalToken()>`, or the same page of the front. The UI handles onboarding and the "no runtime" state. The app shows no dialog at start.
- Tray menu: Open Knoll, the profiles (a check mark on the current one, a click makes it current), Add profile… (opens `/profiles?add=1`), relay host status, one line per node link (connected or the error), runtime status, Open logs folder, Quit Knoll. The menu refreshes every 5 s.
- Single instance: a second launch shows the window of the first one.
- Closing the window keeps the app in the tray on macOS and Windows. On Linux it quits, because not every Linux desktop shows tray icons.
- While the server in this app runs a relay, a quit of the user asks first (`launch.Quit` has the rule). `ShouldQuit` returns false, a dialog opens, and its **Quit** button quits without a question. A logout does not ask: on macOS, the quit event then has a reason (`internal/session`), and Windows sends `WM_ENDSESSION`.
- While the server in this app runs a relay, the app keeps a crash watcher (`launch.Watcher`): the same executable with `--watch-app`. The app holds its stdin. `stop` on it is a wanted end. When the pipe closes without it, the watcher waits for the end of the app and starts it again with the command of `selfRelaunch`, at most one time a minute. The watcher sends no signal.
- Quit (tray, Cmd+Q, SIGINT, SIGTERM) stops the server cleanly. If the toolkit does not quit within 3 s (AppKit refuses while a dialog sheet is open), the app stops the server and exits by itself.
- Logs: `$KNOLL_HOME/logs/desktop.log`. The file moves to `desktop.log.1` at 10 MiB.

### Notch view (macOS)

When `GET /api/v1/settings` returns `notch_view: true`, the app shows the notch view (user view: [docs/desktop-app.md](../docs/desktop-app.md#notch-view-macos)).

- **Collapsed:** a native black pill exactly as high as the notch (`safeAreaInsets.top`), from the left edge of the notch to just past the count: glyph (when the pill stays within 64 pt) and the count (`99+` above 99). The count is the sum of `dens.running` over `GET /api/v1/nodes`. No notch: as high as the menu bar, top-center under it, four round corners.
- **Expanded:** after 80 ms of hover the same panel grows down (0.18 s) to 400 pt wide, centered on the notch, and shows a `WKWebView` with `/notch.html` under the pill. It collapses 300 ms after the pointer leaves (3 s while the delete confirm is open).
- **Data:** while expanded, the app reads `GET /api/v1/nodes`, then `/api/v1/nodes/{ref}/api/v1/dens` and `/jobs` of each online node every 3 s. It orders the running dens by `last_active_at` (else `created_at`), keeps `notch_max_items`, and sends the list to the page with `window.knollNotch.set(state)`. The page fetches the thumbnails itself (`/screenshot`, every 3 s, only while expanded and only with `notch_previews` on) and calls the den API for Stop, Restart and Delete.
- **Page → app** (`window.webkit.messageHandlers.knollNotch`): `ready`, `open` (an app path for the main window; the panel collapses), `focus` (the delete confirm: the panel may become key without activating the app; after it, the previous app gets the keyboard back) and `refresh`.
- **Settings apply at once:** the in-process server calls `server.Config.SettingsChanged` after each `PUT /api/v1/settings`, which wakes the status loop. Window changes then post an empty event and flush Core Animation, so the panel shows or hides without a pointer event. When the app is attached to a `knoll serve`, the 5 s status poll applies them.
- The panel never takes focus otherwise. It is on all desktops and over full-screen apps, above the menu bar, on the built-in display (else the main display).
- **Pointer:** WebKit sends no mouse moves to a page in a window that is not key, so `:hover` and the CSS cursor never change in the panel. A click sets `:hover`, and it then stays. The root view has an `NSTrackingActiveAlways` tracking area with `NSTrackingMouseMoved` and gives each move to `window.__notchPointer(x, y)` (`ui/src/notch/pointer.ts`). The page marks the element under the pointer and its ancestors with `data-hover`, and returns its CSS cursor. The CSS styles `[data-hover]`, never `:hover`. The app sets the pointing hand itself. A background app can set the cursor only with the private window server property `SetsCursorInBackground`. A hidden test run does not set it and does not change the cursor. Clicks and `:active` work as before (`acceptsFirstMouse`).
- **Tooltips:** a native `title` tooltip also never shows in a window that is not key, so notch buttons have no `title`. `pointer.ts` shows its own `.notch-tip` element after the pointer rests 500 ms on a `[data-tip]` element or a button with `aria-label`. Each move restarts the wait. Another element or a click hides it at once. It goes above the element, else below, and moves sideways to stay 4 px inside the page.
- Code: layout, list and hover state machine in `internal/launch/notch.go`, the controller in `internal/launch/notchctl.go` (unit tests with a fake surface), AppKit in `internal/notchpanel` (`panel_darwin.m`; `panel_test.go` sends real AppKit mouse events to a hidden panel), the page in `ui/notch.html` + `ui/src/notch/`.

Why a native pill plus a web view: the collapsed pill must match the notch to the point and must never wait for a page, so AppKit draws it. The expanded list needs thumbnails, buttons, a confirm and the den API with the local token; the UI code and API client already do this, so a small separate Vite entry (`notch.html`, no app boot, no router) renders it in a `WKWebView` inside the same panel. A full native list would duplicate the API client and the actions in Objective-C. A second Wails window cannot be a non-activating panel at the notch level.

### The `knoll` command on the PATH

Every package ships `knoll` built with the same version: `Knoll.app/Contents/Resources/bin/knoll` (not `Contents/MacOS`: on a case-insensitive disk `knoll` and `Knoll` are one name), `/usr/bin/knoll` in the .deb, `usr/bin/knoll` in the AppImage, `knoll.exe` next to `knoll-desktop.exe` on Windows. While `Settings.install_cli` is on (default), the app keeps it on the PATH (code: `internal/clipath`):

| OS | On | Off |
|---|---|---|
| macOS | Symlink `/usr/local/bin/knoll` (when that directory is writable and on the login shell PATH) or `~/.local/bin/knoll` to the bundled binary. When `~/.local/bin` is not on the PATH, one line with the marker `# added by the Knoll app (install_cli)` goes into `~/.zprofile`. | Removes the app's symlink and the marked line. |
| Linux AppImage | Copies the bundled binary to `~/.local/share/knoll/bin/knoll` (`$XDG_DATA_HOME` honored; the AppImage mount path changes on every start) and links `~/.local/bin/knoll` to it. | Removes the link and the copy. |
| Linux .deb | The package owns `/usr/bin/knoll`. The app does nothing. | Same. |
| Windows | Copies `knoll.exe` to `%LOCALAPPDATA%\Knoll\bin` with the marker file `knoll-desktop.json` next to it, and adds that directory to the user PATH (`HKCU\Environment`, then `WM_SETTINGCHANGE`). | Removes the copy and the marker, and the PATH entry when the app added it. |

- The app never replaces a `knoll` it did not install: a regular file, or a symlink that does not point into a `Knoll*.app` or the app's copy (macOS, Linux), or a `knoll.exe` without the marker (Windows). It reports a conflict instead.
- `GET /api/v1/desktop/cli` (local token, in the server of the app or in its front) applies the setting and returns `{"enabled","state","path","target","path_note","message"}`; `state` is `installed`, `removed`, `conflict`, `unsupported`, `error` or `pending`. The Settings page shows it next to the toggle.
- `knoll-desktop --remove-cli` removes what the app installed and exits. The Windows uninstaller runs it.

### Start at login

`Settings.start_at_login` (default off) is applied by `internal/autostart` in the status loop, like `install_cli`. User view: [docs/desktop-app.md](../docs/desktop-app.md#start-at-login).

- macOS 13 and later: `SMAppService.mainApp` (`internal/autostart/loginitem_darwin.m`). macOS 11 and 12: a LaunchAgent `~/Library/LaunchAgents/com.mburakdonmez.knoll.login.plist`. The app must run from a `.app` bundle, else the state is `unsupported`.
- Windows: `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` value `Knoll`. Task Manager's switch (`…\Explorer\StartupApproved\Run`) is read, never written. Linux: `$XDG_CONFIG_HOME/autostart/knoll.desktop`.
- `--background` keeps the window hidden. SMAppService starts the app with no arguments: on macOS the window waits for `NSApplicationDidFinishLaunching` and stays hidden when the first Apple event says `keyAELaunchedAsLogInItem`.
- `GET /api/v1/desktop/start-at-login` applies the setting and returns `{"enabled","state","entry","command","message","open_settings"}`. `POST /api/v1/desktop/start-at-login/open-settings` opens Login Items (macOS 13 and later).

## Toolkit: Wails v3

| Option | Window + WebSockets | Tray | Native dialogs | Single instance | Windows build | Verdict |
|---|---|---|---|---|---|---|
| `webview/webview_go` | yes | no | no | no | CGO + MinGW | Too small: tray, dialogs and single instance would need three more libraries. Last commit 2024. |
| Wails v2 | yes | no (v2 has no tray) | yes | yes | no CGO | Built around its own asset server and CLI. A remote URL as the main page is a workaround. |
| **Wails v3 (v3.0.0)** | yes | yes | yes | yes | no CGO | Chosen. A plain Go library (`application.New`), no CLI needed to build. A window can load any URL. Tray, dialogs, single instance, menus and an AppImage tool are included. |
| Tauri / Electron | yes | yes | yes | yes | n/a | A second language and runtime next to Go. The server could only run as a sidecar. |

The server runs in-process: Wails owns the main thread, and the server runs on goroutines. A sidecar process is not necessary.

Platform webviews: WKWebView (macOS), WebView2 (Windows), WebKitGTK 4.1 with GTK 3 (Linux, build tag `gtk3`). The page comes from `http://127.0.0.1:<port>`, so WebSockets (VNC, terminal) connect like in a browser.

## Build

The package has the build tag `desktop`, so `go build ./...` and `go vet ./...` skip it and do not need a C toolchain.

```sh
make ui                 # once: builds the SPA that the server embeds (bun)
make desktop            # bin/knoll-desktop and bin/knoll for this machine
make dist-desktop       # packages for this OS into dist/
```

| OS | Tags | CGO | Needs |
|---|---|---|---|
| macOS | `desktop,production` | 1 | Xcode command line tools |
| Linux | `desktop,gtk3,production` | 1 | `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` (`file` for the AppImage) |
| Windows | `desktop,production`, `-ldflags -H windowsgui` | 0 | Go only; cross-compiles from any OS. Run `go run ./desktop/tools/assets winres -version vX.Y.Z` first for the icon, manifest and version resources. |

Packages (`scripts/`). `scripts/release.sh` runs all of them for a release (see [docs/releasing.md](../docs/releasing.md)).

| Script | Output |
|---|---|
| `package-macos.sh` | `Knoll.app` (universal arm64 + x86_64, ad-hoc signed, `knoll` in `Contents/Resources/bin`), `Knoll-<v>-macos-universal.dmg` and `.zip` |
| `package-linux.sh` | `knoll_<v>_<arch>.deb` (nfpm: app, `/usr/bin/knoll`, desktop file, icons) and `Knoll-<v>-linux-<arch>.AppImage` (`wails3 generate appimage` bundles WebKitGTK, then the script adds `usr/bin/knoll`) |
| `package-linux-container.sh` | Runs `package-linux.sh` in an Ubuntu 22.04 container, here or on a Docker host over ssh (`KNOLL_LINUX_HOST`) |
| `package-windows.sh` | `Knoll-<v>-windows-amd64-setup.exe` (NSIS, per-user, installs WebView2 when missing) and `.zip`, both with `knoll.exe`. Cross-built on any OS with `makensis`. |
| `dist-cli.sh` | `knoll_<v>_<os>_<arch>.tar.gz` / `.zip` for linux, darwin, windows on amd64 and arm64 (`CGO_ENABLED=0`) |

## Icons

`assets/icon.svg` is the only source of the app icon, `assets/tray.svg` of the macOS menu bar template icon. `make icons` (`go run ./desktop/tools/assets icons`, pure Go) writes `build/appicon.png`, `build/icon.icns`, `build/icon.ico`, `build/tray*.png` and `build/hicolor/*`. The outputs are committed.

## Signing and notarization (later)

The macOS app is ad-hoc signed only, and the Windows files are not signed. [docs/releasing.md](../docs/releasing.md#signing-and-notarization) tells what a signed release needs.

## Test-only environment variables

These exist for automated checks. They are off by default.

| Variable | Effect |
|---|---|
| `KNOLL_DESKTOP_TEST_HIDDEN=1` | No Dock icon (accessory app), the window stays hidden, no tray, no dialogs (logged instead). The notch panel works as usual but with alpha 0, 20000 pt below its real place; the log shows its real frames (`notch view frame`) and `notch view on/off` with the window server state. The single-instance key is `com.mburakdonmez.knoll.test`, so a test run never reaches (or shows the window of) the app you use. |
| `KNOLL_DESKTOP_TEST_HOVER=<enter>/<leave>` | With `KNOLL_DESKTOP_TEST_HIDDEN=1`: the pointer "enters" the notch view this long after the server answers and "leaves" it later, for example `6s/16s`. |
| `KNOLL_DESKTOP_TEST_NO_NOTCH=1` | With `KNOLL_DESKTOP_TEST_HIDDEN=1`: lay out the notch view as on a display without a notch. |
| `KNOLL_NOTCH_SHOTS=<dir>` | `go test ./desktop/internal/notchpanel` (after `make ui`): move a real AppKit pointer over buttons of the real notch page in a hidden panel, and write `notch-hover-delete.png`, `notch-hover-footer.png`, `notch-tip-delete.png` and `notch-tip-jobs.png` to `<dir>`. |
| `KNOLL_DESKTOP_TEST_AUTOCLOSE=<duration>` | Quit this long after the UI opened. |
| `KNOLL_DESKTOP_LABEL=<text>` | Window title, first line of the page and dialog titles show this text. The single-instance key gets a hash of the text, so a labelled run never reaches the app you use. |
| `KNOLL_DESKTOP_TEST_CLI=1` | With `KNOLL_DESKTOP_TEST_HIDDEN=1`: manage the `knoll` command anyway (use a temporary `HOME`). Without it a hidden run leaves the PATH alone and the endpoint answers `pending`. |
| `KNOLL_DESKTOP_TEST_LOGIN=1` | With `KNOLL_DESKTOP_TEST_HIDDEN=1`: apply `start_at_login` anyway (use a temporary `HOME`). Without it a hidden run leaves the login items alone and the endpoint answers `pending`. |
| `KNOLL_DESKTOP_TEST_ENV_KEY=<key>` | Windows: read and write the user PATH in `HKCU\<key>` instead of `HKCU\Environment`, with no `WM_SETTINGCHANGE`. |
| `KNOLL_UPDATE_TEST_PUBKEY=<base64 key>` | Only in `UPDATETEST=1` builds (tag `updatetest`): the updater trusts this key in place of the release key. With `KNOLL_UPDATE_BASE` pointing to a local mirror, this tests updates without a release. See [docs/updates.md](../docs/updates.md#test-builds). |

## Known limits

- Linux: tray icons need a StatusNotifierItem host (KDE, or GNOME with the AppIndicator extension).
- The AppImage is built on Ubuntu 22.04 and needs glibc 2.35 or later.
- Links that open a new window (`target=_blank`) do nothing in the app window.
