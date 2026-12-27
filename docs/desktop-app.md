# Desktop app

The Knoll desktop app runs Knoll on your machine and shows the UI in a native window. It is available for macOS, Windows and Linux. It also keeps the `knoll` command on your PATH, so the CLI and `knoll mcp` work in any terminal.

The technical details for developers are in [desktop/README.md](../desktop/README.md).

## Get the app

Download the app for your OS from the [Releases page](https://github.com/mburakdonmez/knoll/releases), or install it with Homebrew on macOS (`brew install --cask mburakdonmez/knoll/knoll`). [Getting started](getting-started.md#1-install-knoll) has the steps and the files.

To build the app from source:

```sh
make desktop            # bin/knoll-desktop and bin/knoll for this machine
make dist-desktop       # the packages of this OS in dist/
```

| OS | Packages | Build needs |
|---|---|---|
| macOS 13 or later | `Knoll.app` (universal: Apple silicon and Intel), `.dmg`, `.zip` | Xcode command line tools |
| Linux | `.deb` and AppImage (amd64, arm64) | `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` |
| Windows 10 or 11 | Setup `.exe` (per user, installs WebView2 when it is missing) and `.zip` | Go only |

The apps are not signed yet. On macOS, Gatekeeper can say that Knoll is damaged or cannot be opened. To open it, run `xattr -dr com.apple.quarantine /Applications/Knoll.app`. On Windows, SmartScreen shows a warning on the first start: select **More info**, then **Run anyway**.

## What the app does

- It starts the Knoll server in its own process, with the same settings as `knoll serve`.
- If `knoll serve` already runs with the same `~/.knoll`, the app uses that server, also when its version is older. On quit, it does not stop that server. All functions of the window work, for example **Pop out**, **Sync clipboard** and the save dialogs. The window then has its own address: `127.0.0.1` with the port of the server + 1 (`7778` by default), or a free port when that one is taken. When `knoll serve` stops, a page that you open in the window tells it and tries again.
- On a Mac with the launchd service of `install.sh --service`, the app waits for the service, also when the app starts first at login, and then uses its server. When the service is not loaded, the app starts its own server only when `config.json` has the options of the service. Else the window names the options and the command that starts the service. When you remove the service, quit Knoll and open it again: an open app does not start a server in its place. To run the server in the app in place of the service, see [Run the relay in the desktop app](relay.md#run-the-relay-in-the-desktop-app).
- It opens the UI. On the first start, the UI shows the setup flow: choose a runtime, connect to relays, done.
- It adds a tray icon (the menu bar on macOS). The tray menu shows the profiles, the relay host status, the teams this machine is shared with (select one, or **Share this machine with a team…**, to open Settings → This machine), the runtime status, **Update to vX…** (when a new version is available), **Check for updates…**, **Open logs folder** and **Quit Knoll**.
- Only one copy runs. A second start shows the window of the first copy. A second start with `--background` does not show it.
- When you close the window, the app stays in the tray on macOS and Windows. On Linux it quits, because not every Linux desktop shows tray icons.
- The log file is `~/.knoll/logs/desktop.log`.

## Settings

The **Settings** page of the app controls the local node and the app.


| Setting | What it does |
|---|---|
| Node name | The name of this node in the UI and in teams |
| Default isolation | The OCI runtime of new dens: `auto` (gVisor when available), `runsc` or `runc` |
| Start Knoll when you log in | Off by default. See below. |
| Keep the `knoll` command on the PATH | On by default. See below. |
| Notch view | macOS only. Off by default. See below. |
| Run a relay in this process | Makes this machine a relay host. See [Relay](relay.md). |
| Updates | Auto, Ask (default) or Off, the channel, **Check now** and **Update now**. A small badge in the header shows a new version. See below. |

## Updates

The app checks for a new version 1 minute after the start and then every 6 hours, in the modes **Ask** and **Auto**. **Update now** downloads the new version, checks its signature, replaces the app and starts it again. Running dens keep running. In **Auto** mode the app downloads the new version in the background and installs it when you quit the app. While a job runs that the restart cancels (for example a build of a den image), **Update now** refuses and tells which job, and **Auto** waits for the next quit. The update waits at most 6 hours from the first refusal. After that, the next **Update now** or quit installs it, and the restart cancels the job. Knoll forgets the wait 7 days after the last refusal. See [Jobs that run during an update](updates.md#jobs-that-run-during-an-update).

A Homebrew cask shows the `brew upgrade` command, and a `.deb` shows the `dpkg` command. On macOS, when Knoll cannot write to the folder of the app, Settings shows **Download**. The `knoll` command inside the app updates with the app. All details: [Updates](updates.md).

## The `knoll` command on the PATH

Each package contains a `knoll` binary of the same version as the app. While the setting is on, the app keeps that binary on your PATH:

| OS | Where |
|---|---|
| macOS | A link `/usr/local/bin/knoll` (when that folder is writable and on the PATH), else `~/.local/bin/knoll`. If `~/.local/bin` is not on the PATH, the app adds one marked line to `~/.zprofile`. |
| Linux AppImage | A copy in `~/.local/share/knoll/bin/knoll` and a link `~/.local/bin/knoll` |
| Linux `.deb` | The package installs `/usr/bin/knoll` |
| Windows | A copy in `%LOCALAPPDATA%\Knoll\bin`, added to the user PATH |

The app never replaces a `knoll` that it did not install. If it finds one, the Settings page shows a conflict. When you turn the setting off, the app removes only what it installed. Open a new terminal after a change to the PATH.

## Start at login

Turn on **Settings → Start at login → Start Knoll when you log in**, or run `knoll settings set start_at_login on`. At login, Knoll opens in the background: the tray icon (and the notch view on macOS) shows, the window does not. Click the tray icon, the Dock icon or the app icon to open the window.

| OS | Login entry |
|---|---|
| macOS 13 and later | Knoll in **System Settings → General → Login Items**. macOS can ask you to allow it: Settings then shows **Open Login Items**. |
| macOS 11 and 12 | `~/Library/LaunchAgents/com.mburakdonmez.knoll.login.plist` |
| Windows | The value `Knoll` in `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`: `"<install folder>\knoll-desktop.exe" --background` |
| Linux | `~/.config/autostart/knoll.desktop` (or `$XDG_CONFIG_HOME/autostart`). It starts the AppImage file or `/usr/bin/knoll-desktop` with `--background`. |

- The app writes only its own entry. If an entry with the same name is there already, Settings shows a conflict and the app does not change it.
- If you turn Knoll off in **Task Manager → Startup apps** (Windows) or in the startup apps of your Linux desktop, Settings tells you so. The app does not turn it back on.
- When you turn the setting off, the app removes its entry. The Windows uninstaller also removes it. On Linux, the entry has `TryExec`, so a removed app does not start.
- The app checks its entry at each start. An AppImage that you moved gets a new entry.
- `knoll serve` without the app does not apply this setting: Settings in a browser shows the switch disabled, with "Only the desktop app can start at login." In the window of the app the switch works, also when the app uses a `knoll serve` that already runs. For a headless `knoll serve` service, use `install.sh --service`.

## Run a relay in the app

Turn on **Settings → Host a relay → Run a relay in this process**. The same card has the listener, the public URL, the trusted proxy and the routes URL. See [Relay](relay.md).

- **Quit:** when you quit an app that runs a relay, it asks "Quit Knoll and stop the relay?". All nodes and people of the relay lose their connection until Knoll runs again, and the dens keep running. The app does not ask at a logout, restart or shutdown of the machine, at a signal, and when an update restarts it. An app that uses the server of a `knoll serve` does not ask, because that server continues to run.
- **Crash:** while the app runs a relay, a small second Knoll process watches it. When the app ends without a quit, this process starts it again in the background. When the app ran for less than 60 seconds, the process waits until 60 seconds after its start. A **Force Quit** also counts as a crash: to stop Knoll, use **Quit Knoll**. The log says "the app ended without a quit".
- **Updates:** the app does not install an update on its own. The relay operator starts it with **Upgrade relay**. See [Updates](updates.md#how-each-installation-updates).

## Notch view (macOS)

The notch view shows your running dens at the MacBook notch, on all your nodes.

- **Collapsed:** a black area as high as the notch, flush with it. It extends to the right of the notch only as far as the count of running dens needs.
- **Hover:** the area grows down and lists the running dens, last used first. Each row shows a thumbnail, the name, the node and a state dot. A desktop den shows a live thumbnail. A shell den shows a terminal tile. A desktop den shows a display glyph before its first screenshot, when **Desktop previews** is off, or when the screenshot fails.
- **Row actions:** Open, Stop, Restart and Delete. Delete asks for a confirm in the row.
- **Pointer:** the button or row under the pointer gets a lighter background, and the pointer shows a hand. Delete turns red. This works while another app has the keyboard focus.
- **Tooltips:** rest the pointer on a button or a row for half a second, and a tooltip shows its name. A row shows the den and its node. The tooltip goes away when you move to another element or click.
- **Footer:** New den, Open Knoll, Settings and **Jobs** with the number of active jobs. The tooltip gives the running and queued jobs. **Jobs** opens the Dens page with the Jobs panel.
- **"+N" row:** shows when more dens run than the list shows. A click opens the Dens page.
- **One row for each den:** this Mac can be on the node list two times: as the local node, and through the relay of a team. A team node can come through two profiles. The list, the count and the Jobs number show each den and each job one time. A den of this Mac uses the local node, so its actions and previews do not go through the relay.
- **Height:** the list is as high as its rows. The footer always shows at the bottom. If rows do not fit, they scroll above the footer.

On a Mac without a notch, the view is a pill as high as the menu bar, at the top center below the menu bar.

Settings (macOS desktop app only):

| Setting | Default | What it does |
|---|---|---|
| **Show running dens next to the notch** | Off | Turns the notch view on |
| **Max dens shown** | 5 | 1 to 10 rows in the list |
| **Desktop previews** | On | Thumbnails of desktop dens. They refresh every 3 seconds, only while the list is open. |

- The view takes the keyboard focus only while a delete confirm is open. Press Esc to cancel the delete.
- The view collapses a moment after the pointer leaves it.
- A change on the Settings page applies at once.

## When the server stops answering

The app and `knoll serve` check their own local listener every 30 seconds. Each check sends `GET /healthz` on a new connection, with a 10-second limit.

After 4 failed checks in a row (about 2 minutes), Knoll does these steps:

1. It writes the stacks of all goroutines to `~/.knoll/logs/hub-stuck-<time>.txt`. The folder keeps the 5 newest dumps.
2. It logs `hub self-check: the local listener does not answer` with the path of the dump.
3. The app starts a new copy of itself in the background, and the old copy quits. `knoll serve` exits with code 70. The `--service` install of `knoll serve` (systemd, launchd or the Windows task) starts it again.

A listener that does not answer shows these symptoms: the tray says **Knoll server not answering**, the node shows offline on the relay, and `curl http://127.0.0.1:7777/healthz` fails at once with `Send failure: Broken pipe` or waits until it times out. Send the `hub-stuck-*.txt` file with the bug report.

The check runs inside the Knoll process. When the whole process stops, the check cannot run, and no dump appears. Quit and open the app again.

## Known limits

- Linux: the tray icon needs a StatusNotifierItem host (KDE, or GNOME with the AppIndicator extension).
- The AppImage needs glibc 2.35 or later.
- Links that open a new window (`target=_blank`) do nothing in the app window.
