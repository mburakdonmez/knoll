# Updates

Knoll checks for new versions and updates itself. The desktop app, `knoll serve` and the `knoll` command all use the same updater.

## Modes

Open **Settings**, then **Updates**. Select a mode:

| Mode | What Knoll does |
|---|---|
| **Ask** (default) | Checks 1 minute after the start, then every 6 hours. When a new version is available, Settings and the header show it, and the tray shows **Update to vX…**. Knoll downloads and installs nothing until you select **Update now**. |
| **Auto** | Checks on the same schedule. It downloads a new version in the background. The desktop app installs it when you quit the app. `knoll serve` replaces its binary at once, and the new version runs from the next start. Homebrew and `.deb` installs update the same way (see below); a `.deb` install in auto mode never asks for a password. |
| **Off** | Makes no network call. **Check now**, **Update now**, the tray item and `knoll update` still work. |

The desktop app installs in auto mode only when you quit it, so an update never stops your work.

### Jobs that run during an update

A restart of Knoll cancels the jobs of the node, and they do not come back. So an update that restarts Knoll does not start while such a job runs or waits: a runtime job, a download, load or build of a den image, or a den clone. A clone to another node counts on both nodes. A recording does not count, because it continues in a new part after the restart.

| Update | What happens while such a job runs or waits |
|---|---|
| **Update now**, **Upgrade** and `knoll node upgrade` | The update does not start, and the error tells which job. Start it again after the job. The dialog names the jobs before you select the button. While Knoll still reads them, the dialog says so, and the button works. A service that Knoll does not restart (see [How each installation updates](#how-each-installation-updates)) does not wait, and the dialog has no warning. Knoll 0.3.1 and older do not tell this about such a service: your Knoll refuses as for the others, and the dialog warns. |
| A job starts while the update downloads | Nothing restarts, and the update ends with the reason. The update stays downloaded. Start it again after the job, with **Update now** or **Upgrade**. The reason goes away when the job ends. |
| Mode **Auto** with a `.deb`, while `knoll.service` runs | The install restarts the service. The first check without such a job installs the update. Knoll checks every 6 hours. When systemd does not tell if the service runs, the update waits too. |
| Mode **Auto** with another `knoll serve` | The update does not wait. It only replaces the files, and the new version runs from the next start. A system install restarts the other services, but not the Knoll that updates. |
| Mode **Auto** with the desktop app | The app installs at the next quit without such a job. The quit itself cancels the job, as every quit does. |
| `knoll update` | Refuses only when the update restarts the running Knoll: a `.deb` with an active `knoll.service`, or a system install with services. The command cannot know if one of these services is the running Knoll, so it also refuses when none of them is. `--yes` does not change this. See [The `knoll update` command](#the-knoll-update-command). |

To update at once, cancel the job in the **Jobs** panel or with `knoll job cancel`.

**The limit.** An update waits at most 6 hours. The time starts at the first refusal, and new jobs do not start it again. After this time, the next try runs, and the restart cancels each job that still runs. Knoll does not start a refused **Update now** or **Upgrade** again by itself: you start it again. In the mode **Auto**, the next try is the next check, so it can take about 12 hours. The desktop app tries at the next quit. The refusal and the dialog tell how long Knoll still waits, or that the restart now cancels the jobs. Knoll forgets the wait after the update, and 7 days after the last refusal. A single job also has a limit: when it runs, or waits in the queue, for more than 6 hours, no update waits for it. The dialog, `knoll update` and `knoll node upgrade` name such a job before the update. A retry of the job starts its time again.

Every team that shares the node can read the reason. So it says only "A den clone runs", without the names of the dens. The **Jobs** panel shows the names to the users who may see the den.

From its last check until the restart, Knoll refuses new jobs of these kinds: "Knoll installs an update and restarts, so the job … cannot start now. Try again after the update." When the update fails, Knoll takes new jobs again. `knoll update` cannot do this: the restart cancels a job that starts after its last check.

A runtime that starts together with Knoll has no job, but an update waits for it too, with the same limit. Knoll waits at most 5 seconds for the answer of the runtimes. When they do not answer, the update goes on.

Knoll does not see these jobs:

- **A den clone to a node with Knoll 0.3.2 or older.** Only the node of the source den has the job. An update of the target node does not wait, and the clone fails. Start the clone again. This includes the update of the target node from such a version to a newer one, because the old version does the check.
- **An import of a den archive.** The import has no job. The restart ends it, and `knoll den import` shows an error. Start the import again.
- **The jobs of other Knoll services on the machine.** A system install restarts each service that runs its binary. The update looks only at the jobs of the Knoll that runs it.

The download of an update is a node job (`Download Knoll 0.3.0`). It shows in the **Jobs** panel and in `knoll job ls`. A cancel of the job stops the download, and the update shows as available again. When the updater runs already, a cancel does not stop it: the job shows as canceled, but the update goes on to its end. The **Updates** card shows its steps and its result, and **Update now** works again after that. The job has no **Retry**: select **Update now** or **Upgrade** to start the update again.

**Den images.** A new version can need new den images. The images of the older version show as **Outdated** and stay usable. The setting **Image updates** (`image_update_mode`: `auto`, `ask` default, `off`) decides if Knoll queues the new images after the update. See [Runtimes](runtimes.md#image-updates).

**Channel**: `stable` (default) gets releases. `beta` also gets pre-releases. While no release exists that is not a pre-release (all 0.x versions are pre-releases), `stable` gets the newest pre-release.

The settings are `update_mode`, `update_channel`, `update_token`, `image_update_mode` and `image_source` in `~/.knoll/config.json`.

## How each installation updates

Knoll finds out how it was installed and updates in that way:

| Installation | What **Update now** does |
|---|---|
| macOS `Knoll.app` | Downloads `Knoll-<v>-macos-universal.zip`, unpacks it next to the app, checks the code signature (`codesign --verify`), and swaps the two apps in one step. The old app stays as `.Knoll.app.previous` (hidden) next to the new one. Then the app starts again. |
| macOS app in a folder that Knoll cannot write (for example `/Applications` of another user) | Shows **Download**. Download the new version and replace the app yourself. |
| Homebrew formula (`knoll` CLI) | Checks that the signed `SHA256SUMS` of the release lists `knoll_<v>_<os>_<arch>.tar.gz`, then runs `brew update --quiet`, downloads the archive into the Homebrew cache (see [The Homebrew download](#the-homebrew-download)), and runs `brew upgrade --formula <tap>/knoll`. The tap comes from the `INSTALL_RECEIPT.json` of the install (default `mburakdonmez/knoll`). Then `<prefix>/opt/knoll/bin/knoll --version` must report the new version. `knoll serve` in a terminal starts the new version; a service (`brew services`) shows its restart command. |
| Homebrew cask (`Knoll.app`) | Checks that the signed `SHA256SUMS` lists `Knoll-<v>-macos-universal.dmg`. The app starts the updater and quits. The updater waits until the app has quit, then: (1) copies the app to `~/.knoll/updates/backup/Knoll.app` (`ditto`); (2) runs `brew update --quiet`, downloads the `.dmg` into the Homebrew cache with its size and speed (see [The Homebrew download](#the-homebrew-download)), and runs `brew upgrade --cask <tap>/knoll`, which uses that file; (3) checks the new app by reading files only, without starting anything in it: the downloaded `.dmg` (`brew --cache --cask`) has the SHA-256 of the signed `SHA256SUMS`, `codesign --verify --strict` passes, and `Info.plist` names the new version; (4) removes the quarantine that Homebrew puts on the app (`--no-quarantine` when the installed brew has it, else `xattr -dr com.apple.quarantine <the path brew reports in "Moving App">`); (5) opens the app and waits until it answers with the new version. When the new app does not answer, the updater stops it, puts the copy back and opens the old app. Then the updater reads the version that Homebrew lists (`brew info --json=v2`, the `installed` of the cask, at most 20 s) and keeps it in `pkg_version` of the run. When Homebrew lists the new version, the result shows `brew upgrade --cask <tap>/knoll` for the next release. When brew failed before its install, Homebrew still lists the old version: the result shows the same command to try again now. In auto mode the updater starts when you quit the app, and does not open it. Step 4 exists because Knoll is not notarized yet. |
| Windows, installed with the setup `.exe` | Downloads the setup. The updater runs it silently after the app quit (`setup.exe /S /D=<install folder>`), then starts the app. The setup cannot go back: a failed setup shows its error. |
| Windows `.zip` | Moves the running files aside (`*.exe.old`), puts the new files in place and starts again. The next start removes the `.old` files. |
| Linux AppImage | Replaces the AppImage file (`$APPIMAGE`) in one step and starts it again. |
| Linux `.deb` | Downloads and checks `knoll_<v>_amd64.deb` into `~/.knoll/updates/<v>/`, with `SHA256SUMS` and `SHA256SUMS.sig` next to it. Then the [root helper](security.md#the-root-helper) installs it (`deb.install`): it checks the signature and the checksum itself, and runs `dpkg -i`. No password. Without the helper, **Update now** and `knoll update` first set it up (one password prompt), and auto mode waits (`root_setup` in the status). The desktop app starts again, and the package restarts the `knoll.service` user service of the user when it runs. |
| `knoll` from `install.sh` or `install.ps1` | `knoll update` replaces the binary in one step. On Windows, it renames the running `knoll.exe` to `knoll.exe.old` first. |
| `knoll` that only root can replace (`install.sh --system`, `/usr/local/bin/knoll`), Linux and macOS | Method `system`: the updater replaces the binary with a few root commands and restarts the system services that run it. See [System installs](#system-installs). |
| `knoll serve` in a terminal | **Update now** replaces the binary while the server runs. Then the server starts the new version in the same process. |
| `knoll serve` under systemd with `Restart=always` or `Restart=on-failure` | **Update now** replaces the binary, then `knoll serve` exits with code 75 and systemd starts the new binary. The updater runs in its own transient unit (`systemd-run`), so the restart does not stop it. |
| `knoll serve` under launchd | **Update now** replaces the binary, then Knoll runs `launchctl kickstart -k` for its job. |
| `knoll serve` as another service (a systemd unit without such a `Restart=`, a Windows service) | **Update now** replaces the binary. Knoll does not restart the service: Settings shows the command, for example `systemctl --user restart knoll.service`. |
| A relay host (`--relay-host`) | Checks for updates on the schedule and shows them, but installs nothing on its own. Only the relay operator starts an update: **Relays** page, **Upgrade relay**, or `knoll relay upgrade`. This works for the `knoll` binary from `install.sh` or a release archive, and for the desktop app that runs a relay, also from Homebrew: the app quits, the updater installs the new version, and the app starts again. In mode **Auto**, the quit of an app that runs a relay installs nothing. For an app that runs a relay, use **Upgrade relay**, or quit Knoll before `brew upgrade`: Homebrew asks the app to quit and goes on after some seconds, also when the question of the app is still open. |
| The server image (`docker compose`) | Knoll does not update a container. **Upgrade** shows the command: `docker compose pull && docker compose up -d`. |
| A development build (`make build`) | Does not update. |

The `knoll` command inside the desktop app updates with the app.

## The updater process

Every installation installs through the same updater: the `knoll` binary of the version that you update to, started as `knoll update run --job <id>` (hidden). So a change to the updater (its steps, its window) shows on the update to the version that has the change.

1. The app or the server downloads and checks the release (signature and checksum). It also gets the updater of the new version: the `knoll` binary in the download (the CLI archive, the macOS app, the Windows `.zip`), or else the CLI archive `knoll_<v>_<os>_<arch>.tar.gz` (`.zip` on Windows) of the same release. The CLI archive goes through the same checks as the update file.
2. It writes the request to `~/.knoll/updates/run/<id>.json` and puts the new `knoll` at `~/.knoll/updates/run/<id>/knoll`. Before anything starts this file, it removes the quarantine of this file only (macOS), and reads the version in the file: it must be the new version. Then it runs `knoll update run --protocol` (see [Who runs the updater](#who-runs-the-updater)). The id is the id of the `Update Knoll to <v>` job.
3. It starts the updater detached: in its own session on macOS and Linux, without a console on Windows, and in a transient systemd unit when `knoll serve` is a systemd service.
4. The desktop app quits. The updater waits until it has quit. A server keeps running while the updater installs.
5. The updater keeps a copy of the old version (`~/.knoll/updates/backup/`, or `.Knoll.app.previous` next to the app), installs the new version and checks its files. When the disk has another version than the Knoll that runs, see [Another version on the disk](#another-version-on-the-disk).
6. It starts the new version (a server restarts itself) and waits until the local API answers with the new version (2 minutes).
7. When the new version does not answer, it stops it, puts the copy back and starts the old version. On macOS and Linux, it kills a new version that does not stop in 15 seconds. On Windows, the new version of a `knoll serve` is another process, because Windows cannot replace a running process. The server names this process in `updates/run/<id>/restarted.json`, with its id and its start time, and the updater ends exactly this process. A server of version 0.3.3 or older does not name it: a new version that hangs then keeps the port, and you must end it. A `.deb` and the Windows setup cannot go back. After a failed update of `knoll serve` in a terminal, the old version runs in the background (see [The old version in the background](#the-old-version-in-the-background)).

When the install of a server fails before step 6, the updater puts the old files back and does not touch the server: it still runs the old version, in its terminal or its service. When that server ended, the updater starts nothing. The result tells you to start it again.

The updater writes each step, the last output lines and the result to the run file. One updater runs at a time. It holds a lock of the operating system on `updates/run/updater.flock`, and the lock ends with its process. Do not remove this file while an update runs. The home folder must be on a disk that has file locks, else the update does not start. `knoll update` then shows the error with the name of the file. **Update now** says that the updater did not start and names `updater.log`, which has the error. `updates/run/updater.lock` has the pid of the updater. Knoll 0.3.2 and older know only this file, so the updater also looks at it. It logs to `~/.knoll/logs/updater.log`.

On macOS a small window shows the steps while the app is closed, and closes 4 seconds after the end. The active step has a spinner. A download step shows its sizes, its speed and the time left, for example "Download v0.3.1 — 23.4 of 52.2 MB · 6.1 MB/s · 0:05 left", and the bar shows the percent. While a step has no percent (`brew update`, the install), a part of the bar slides from end to end. The text uses the label colors of macOS, in light and dark mode. The window asks for the focus when it opens, and one more time when Knoll has quit. It stays above the windows of other apps until it closes. The window comes from the updater of the new version.

The new process reads the run file. The **Updates** card shows the steps and the result ("Updated to v0.3.1", or "Update failed, back on v0.3.0: <reason>"), a toast shows the result once, and the **Jobs** panel shows the finished job with the same id. When the updater exits, the new process removes the updater binaries (`updates/run/<id>/`). A UI that is open during the restart connects again and shows the steps it missed. When the updater stopped before its end, the next start ends the run: the version that runs tells the result. Auto mode does not try a version again after it failed. **Update now** does. A remote upgrade of a node uses the same updater on the node, and the node shows the result as the job result.

### Another version on the disk

The files on the disk can have another version than the Knoll that runs. This happens when you run `knoll update`, `brew upgrade`, or replace the files yourself, and do not start Knoll again. It also happens in mode **Auto** with `knoll serve`, and when two Knolls with two home folders run the same binary. The updater reads the version of a file before it uses the file as an old version.

**The version that an update replaced stays.** After a good update, the `knoll` that it replaced stays as one hidden file (about 50 MB). A later update replaces this file, but not while the Knoll of the same home still runs the version in it. So after more `knoll update` runs, the file still has the version that runs.

**Before the restart**, a failed update puts back the version that was on the disk. The Knoll that runs goes on.

**After the restart**, when the new version does not answer, the updater starts the first of these versions that is there:

1. The version that ran before the update.
2. The kept version, when it is newer than the version that ran.
3. The version that was on the disk.
4. An older kept version. This is the last choice, because a relay does not start with the database of a newer version.

The updater runs the kept version with `--version` before the restart. When this fails, the updater uses the next version of this list. The result names the version that is back.

**When there is no way back**, only the new version is on the disk, and Knoll has no kept version that it can use. For example, this happens after `brew upgrade`, after you replaced the file yourself, or with a system install. The update goes on:

- The log of the update says before the restart that there is no way back.
- When the new version does not answer, the updater starts it one more time. When it does not answer again, the result says "Knoll has no copy of another version to go back to".

To have a way back, use **Update now** or `knoll update`, and not another program. The table shows which installations keep the replaced version.

| Installation | The updater reads the version | Where the replaced version stays |
|---|---|---|
| `knoll` from `install.sh`, `install.ps1` or a release archive | yes | `.knoll.previous` next to the binary (`.knoll.exe.previous` on Windows). Each Knoll that runs this binary uses it. |
| Homebrew formula | yes | `~/.knoll/updates/.knoll.previous`. A plain `brew upgrade` keeps none, and a Knoll with another home does not find it. |
| `knoll` that only root can replace | yes | It does not stay. |
| macOS app, Homebrew cask, Windows `.zip` | yes | It does not stay for a later update. The macOS app stays as `.Knoll.app.previous`, as before, but no later update uses it. |
| Linux AppImage | no: its files are compressed | It does not stay. |
| Linux `.deb`, Windows setup | no: these updates cannot go back | It does not stay. |

The updater cannot read the version of a development build. It copies such a file as before.

**Update now after mode Auto.** Mode **Auto** with `knoll serve` puts the new version on the disk and does not restart Knoll. When you then select **Update now**, or upgrade the node from another machine, the updater restarts Knoll without a new download, checks that the new version answers, and goes back when it does not. A system install, and an installation without a kept version, only restart, without this check. Knoll also only restarts when no updater can start, for example without free disk space.

### A stop of the server during its update

When you stop a `knoll serve` in a terminal (Ctrl-C or SIGTERM) while the updater works, the update goes on, but the updater does not start Knoll. The terminal tells you this. The new version stays on the disk, and the result says "Installed v0.3.1: it starts the next time you run knoll serve". You can start `knoll serve` again at once: the result then says which version runs. If it is the old version, restart it to use the new one.

- The server leaves the file `updates/run/<id>/stopped` for the updater. A Knoll of 0.3.2 or older does not leave it: the updater then waits for the new version, goes back, and starts the old version in the background.
- On Windows, this works until the server restarts into the new version. After that, a stop counts as a new version that does not answer.
- A stop in the first moment after the restart, before the new version is ready for signals, looks like a crash. The updater then goes back and starts the old version in the background.
- This does not apply to a service. When you stop a service during its update, the updater can go back to the old version and start the service again. Stop the service again after the end of the update.
- The updater then does not check that the new version answers, and it cannot go back. If the new version does not start, install the old one again, for example with `knoll update --version 0.3.0`.

### The old version in the background

The updater has no terminal. So when the update of a `knoll serve` in a terminal fails, it cannot start the old version in that terminal again. The old version then runs in the background: Ctrl-C does not stop it, and it stays after you close the terminal. This does not apply to a service or to the desktop app. They start again as before.

- **Where you see it.** The result of the update in **Settings**, **Updates** and in the job ends with "v0.3.1 now runs in the background (process 4744)". The log of the run and `~/.knoll/logs/updater.log` have the command that stops it. The updater names a process only when it is the Knoll that answers. On macOS and Linux, the `knoll serve` in the terminal tells it before it ends, but not when the new version crashed or hangs. On Windows, the terminal does not tell it.
- **To go back to the terminal**, stop the background process, then start `knoll serve` again:

  ```sh
  kill 4744                  # macOS and Linux: the process id from the result
  taskkill /F /PID 4744      # Windows
  ```

- **If you start `knoll serve` while the old version runs in the background**, the error says that the port is in use. Look at the result of the update for the process id.

Dens keep running in each case.

### Who runs the updater

The run file has `protocol` (now 2): the format of the request. Protocol 2 adds `request.root` (a system install) and `request.prepared` (the download and check steps of the manager show as done). The updater of the new version runs the request only when all of these are true:

1. The release has an updater for this system, and the file passes the checks of the release.
2. The binary has the release mark of the new version. Release builds link `knoll-release-version:<v>;` into the binary, and Knoll reads this text from the file, without a start.
3. `knoll update run --protocol` answers the protocol of the run file or a newer one.
4. It takes the run within 15 seconds: its pid is in the run file, or it holds the updater lock.

When one of these is false, the updater of the installed version runs the request, as before this change. After mode **Auto** installed the new version, this is the kept version (see [Another version on the disk](#another-version-on-the-disk)). The request then names that binary (`request.updater`, a copy in `updates/run/<id>/installed/`), and `request.fallback` tells why. The first line of the run log tells it too. A late updater of the new version sees that the request names another binary, and stops without a change. The run file of an older manager has no `protocol`: the updater fills the missing fields. A run file of a newer protocol is refused: that updater stops without a change, and the manager starts the updater of the installed version. `updater_version` in the run file is the version of the updater that ran.

The rollback stays in the updater of the new version. It knows the copies of the old version that it made, so it does not need the old updater.

A `.deb` or system install runs the updater of the new version as the user, but the root part stays the installed root helper: a file that the user downloaded never runs as root. The helper checks each release file with its own built-in key. After a successful update, the updater gives the helper the checked CLI archive of the new version (`helper.update`), so the helper has the new version too. The `knoll update` command runs the updater of the new version in the foreground (`--foreground`: it prints the steps, and Ctrl-C stops it).

### The Homebrew download

Homebrew does not show the size or the speed of its download. So, after `brew update`, the updater downloads the file itself:

1. `brew info --json=v2` gives the version, the URL and the SHA-256 of the cask or formula in the tap. `brew --cache` gives the path where Homebrew looks for the file.
2. The SHA-256 of the tap must be the same as the SHA-256 in the signed `SHA256SUMS`. When it is not, the update stops before `brew upgrade`.
3. The updater downloads the file to that path (`<path>.part` first), with the GitHub token only for a GitHub URL. Then it checks the SHA-256 against the signed `SHA256SUMS`.
4. `brew upgrade` finds the file in its cache and does not download it again.

A formula installs the CLI archive, and the manager downloads the same file for the updater. The updater copies this checked file into the Homebrew cache in place of a second download.

The run file has the sizes, the speed and the time left (`bytes_done`, `bytes_total`, `bytes_per_sec`, `eta_sec`), so the **Updates** card and the **Jobs** panel show them too. When the updater cannot do this (no `brew info`, the tap does not have the new version yet, an error, or no data for 30 seconds), it removes its partial file, and Homebrew downloads the file itself. The step then shows no size.

## Remote upgrades

You can update the Knoll of another node from the **Nodes** page, the node page, **Settings**, **Updates**, **Relay and nodes**, or the CLI. The relay operator updates the relay host from the **Relays** page or the relay **Settings** tab. Each row shows its version, and an arrow chip with the new version when one exists for its channel.

Every target has the same **Upgrade** button and the same dialog: a node, the relay host, and this app (**Update now** in **Settings**, **Updates**). The server side is one function too (`update.Manager.Upgrade`): only the caller and its permission differ (this machine, a hub with the `upgrade` action on a node, or the relay operator).

Two rows of a node table run another upgrade of the same kind:

- **This machine** (the local node, also when a relay shows it): **Upgrade** opens the dialog of **Update now** in **Settings**, **Updates**, and runs the same update of this app.
- **A node that also runs the relay** (`knoll serve --relay-host`: the node and the relay are one process): **Upgrade** runs the same upgrade as **Upgrade relay**, with its progress view, its release files and its token rules. It needs the relay operator role. The confirm says that the relay restarts too, and that every node and user loses it for a few seconds. `knoll node upgrade`, the MCP tool `upgrade_node` and the Node API through that relay do the same: the relay answers the node upgrade of its operator as the relay upgrade. Another user, also a team owner or manager, gets 403 "This node also runs the relay: upgrading it restarts the relay, so it needs the relay operator role", and the relay does not give that user the `upgrade` action on this node.

1. Select **Upgrade**. You need the `upgrade` action on it (owners and managers have it; see [Teams and permissions](teams-and-permissions.md)).
2. Confirm. The dialog names the versions and what restarts: the node, the app that quits and starts again, the relay on the same machine, or the relay with every connection.
3. The target checks for the newest release of its channel first, one check for each upgrade, so that one upgrade reaches it also when the scheduled check of the target is older than the release. The target queues one job, `Update Knoll to <version>`, in the **Jobs** panel. The job downloads and checks the release, and installs it. The dialog shows its progress with the version that the target installs (see [The progress view](#the-progress-view)). When the check fails, the target installs the newest version that it knows.
4. The target restarts into the new version. A node keeps its node id, and its links connect again. Dens keep running.

While a job runs or waits on the target that the restart cancels, the target answers 409 `conflict` with the reason (see [Jobs that run during an update](#jobs-that-run-during-an-update)). Knoll 0.3.1 and older refuse only for a runtime job, and they have no limit: they refuse until the job ends. For such a node, your Knoll (`knoll serve` or the app) looks at the jobs of the node before it sends the upgrade. It gives the same answer with the same limit, and it keeps the start of the wait in memory. Nobody looks at the other jobs in two cases: an older relay host, and an upgrade of an older node through a relay without a Knoll on your machine. Then look at the jobs first: in the upgrade dialog, or with `knoll job ls --node <node>`. An older node also hides a clone of a den that your team may not see. Your Knoll cannot see that clone, and the restart cancels it.

When the target cannot upgrade now, it answers 409 `manual_update` with the reason. The dialog shows the reason and the action that removes it, then starts the upgrade again by itself:

| Reason | Error field | Action in the dialog |
|---|---|---|
| No GitHub token, and GitHub refuses the release check without one (the limit for requests without a token, or a private fork), or a Homebrew tap that downloads with a token | `needs_token` | The text "Set a GitHub token in Settings → Updates on <target>, then select Try again", and **Try again**. A token never goes from your Knoll to another machine: set it on the target itself. Your Knoll first offers its release files (see [A node without a GitHub token](#a-node-without-a-github-token)), so this refusal is rare: it shows when your Knoll cannot read the releases either, or for a Homebrew tap that downloads with a token. |
| The install needs root, and the [root helper](security.md#the-root-helper) of the target is not set up | `root_setup` | **Set up root access**, when the target has the node feature `root_helper`: the target shows its own password dialog on its desktop, one time. Knoll never asks for a password in the app. |
| Any other reason (nobody is logged in to the desktop of that Mac, Knoll does not find `brew`) | | **Try again** |

No page shows a command to copy for an update. The CLI prints the command for the terminal (`knoll node upgrade`, `knoll relay upgrade`, `knoll upgrade --all`). The tables have no note in a row: the reason and the action live in the dialog.

A target that can never upgrade from here keeps its **Upgrade** button, but the button is off, and its tooltip says why in one line: a container, no permission (the tooltip names the `upgrade` action, or the relay operator role for a node that also runs the relay). A node older than a feature that the UI needs shows a chip **Needs Knoll vX** in place of the feature, with **Upgrade** when the node can upgrade from here.

### The desktop app from Homebrew (cask)

**Upgrade** on a Mac that runs the Knoll app from `brew install --cask` runs the same update as **Update now** in the Settings of that Mac: the app quits, the updater runs `brew upgrade --cask` (see [How each installation updates](#how-each-installation-updates)), checks the new app and starts it again. When the new app does not answer, the updater puts the old app back and starts it. The confirm says "The Knoll app on <node> quits, Homebrew upgrades it, and the app starts again", and the progress view follows the steps through the restart.

The target refuses (409 `manual_update`) only in these cases. The same rules apply to a node, a relay host and this app, except the desktop login, which only a remote caller needs:

| Case | Reason in the dialog |
|---|---|
| The cask of the tap downloads with the private download strategy, and the target has no token (`update_token`, `KNOLL_RELEASE_TOKEN` or `HOMEBREW_GITHUB_API_TOKEN`). Homebrew stops without a token, also when the file is in its cache. | "The Homebrew tap <tap> downloads Knoll only with a GitHub token, and this Knoll has no GitHub token". The error has `needs_token`: the dialog says to set a token on that Mac (**Settings**, **Updates**). |
| Nobody is logged in to the desktop of that Mac as the user of Knoll (`launchctl print gui/<uid>` finds no domain). | "Nobody is logged in to the desktop of that Mac as the user of Knoll, so the app cannot start again after the upgrade: log in there, then try again" |
| Knoll does not find `brew`. | "Installed with Homebrew, but Knoll does not find the brew program on that Mac: repair Homebrew there, then try again" |
| `knoll serve` of the `knoll` inside the app, not the app. | "This knoll is part of the Knoll app that Homebrew installed: the app upgrades it (Settings, Updates on that Mac)" |

The error also has `command` (`brew upgrade --cask …`) for the CLI.

**Settings**, **Updates**, **Relay and nodes** compares each online node with the newest version of its channel. The summary line says that all nodes run the newest Knoll only when Knoll knows the state of each node and each node is current. Else it counts the nodes that are up to date, the nodes with an update, and the unknown nodes. A node is unknown when its own check failed or never ran, and your Knoll knows no newer version for its channel. The list shows each node with an update (with **Upgrade**) and each unknown node, with a short hint, for example "This node cannot check for updates: it needs a GitHub token".

### Upgrade all

**Upgrade all** in **Settings**, **Updates**, **Relay and nodes** upgrades every node and relay host that you may upgrade, across all your profiles, then this machine. `knoll upgrade --all` and the MCP tool `upgrade_all` do the same. Your Knoll runs it (`POST /api/v1/updates/all`), and each target gets the same upgrade as its **Upgrade** button.

1. Select **Upgrade all**. The dialog lists every target in the order of the run, with its versions. A target that is offline, already on the newest version, or that you may not upgrade shows **Skipped** with the reason. Nothing is left out without a reason.
2. Select **Upgrade N**. The run goes in this order:
   1. The nodes, three at a time.
   2. The relay hosts and the nodes that restart a relay, one at a time. A node that also runs a relay upgrades once, as the relay ("with node <name>").
   3. This machine, last. Knoll restarts, and the app loads again.
3. Each running target shows its progress in its row. A failed target does not stop the others. A target with a job that its restart cancels fails with the reason, until its wait is over (see [Jobs that run during an update](#jobs-that-run-during-an-update)). **Cancel the rest** cancels the targets that did not start; the running ones go on to their end.
4. At the end, the dialog shows the summary: upgraded, failed with the error, canceled, and skipped with the reason. **Try again** on a failed or canceled target runs it again.

Each relay restart drops its nodes and users for a few seconds. Your Knoll keeps the run in `updates/upgrade-all.json` while this machine upgrades, so after the restart **Relay and nodes** shows **Last upgrade of all** with the summary.

### The progress view

After **Upgrade**, the dialog shows the progress of the target:

1. The steps of the job: **Download**, **Unpack and check**, **Save a copy**, **Install** (for a system install: "as root (sudo)"), **Check**, **Restart** of the system services, **Start**. A download shows its size and speed.
2. "Restarting <node>…" while the node restarts and does not answer through the relay.
3. The result: "Updated to vX", or "Rolled back: <reason>" with the rollback steps.

The view reads the jobs of the node (`GET /api/v1/nodes/{ref}/api/v1/jobs`) every second. The new process of the node shows the job with the same id, the start time of the job before the restart, and the result of its run file, so the view continues after the restart. To open the view again, select **Show progress** or **Show steps** on the job in the **Jobs** panel, or **Upgrade progress** (**Last upgrade** after the end) on the node page. **Upgrade relay** shows the same view from the run of the relay host (`GET /api/v1/admin/update`), and **Update now** from the update status of this app (`GET /api/v1/updates`).

`knoll node upgrade`, `knoll relay upgrade` and `knoll upgrade --all` follow the same job and the same run through the restart. They end when the target runs the new version, or when the update failed. A target that restarts, or that still answers with its old version while the updater works, is not the end.

### System installs

A `knoll` binary in a folder that the user of Knoll cannot write (for example `/usr/local/bin/knoll`, owned by root) has the update method `system` on Linux and macOS. The updater runs as the user. The [root helper](security.md#the-root-helper) does each root step:

1. `binary.backup` keeps the old version as `<binary>.knoll-backup`.
2. `binary.install` checks the signature of `SHA256SUMS` and the checksum of the CLI archive itself, takes `knoll` out of it, and puts it in place in one step, with the mode and the owner of the old binary.
3. The updater checks that the new binary reports the new version.
4. `service.restart` for each active system service whose `ExecStart` runs the same binary (for example `knoll-relay.service`). The service of the process that asks restarts the usual way.
5. After the new version answers, `binary.drop-backup`.

On a failure, `binary.restore` puts the old version back, and the services restart again.

**Health check.** A relay service (`--relay-host`) must answer with the new version at `/api/v1/relay/info` on its `--relay-listen` address. Another service must stay active. A service that fails, or that systemd starts again 2 times after the restart (`NRestarts`), fails the check at once: the old version goes back after seconds, not after the timeout. Then the server of the node restarts and must answer with the new version, as for every update.

**How Knoll gets root**, in this order:

1. The root helper, when it may replace this binary (`binaries` in its config). This also works for a remote upgrade and in auto mode.
2. The setup of the root helper without a prompt, when Knoll runs as root or `sudo -n` works. This also adds the binary to a helper that was set up without it: `root_helper` then has `state: missing` and the reason, not `ready`.
3. A sudo rule of an older Knoll that allows each exact root command (`sudo -n -l`). Such a rule still works, but it is not needed any more.
4. The setup of the root helper with one password prompt: **Update now** in a local session, or `knoll update` in a terminal. Never in auto mode.
5. Else the status has `root_setup` and the command `knoll root-helper setup`. A remote upgrade answers `manual_update` with `root_setup: true`, and the dialog offers **Set up root access**.

### A node without a GitHub token

A node that cannot read the releases (no network access to GitHub, the GitHub limit for requests without a token, or a private mirror) can still upgrade with the files of your Knoll (the hub that you use):

1. Your Knoll reads the newest version of each channel with its own token. **Relay and nodes** shows **Update available** for a node that cannot check when your Knoll knows a newer version for the channel of that node. When the node runs that version, **Relay and nodes** shows **Up to date** with the hint "Checked by this machine". **Unknown** shows only when neither the node nor your Knoll knows the newest version.
2. Select **Upgrade**. Your Knoll offers that version to the node. When the check of the node fails, the node asks for the release files. To let the node check and download by itself, set a token on the node itself (see [The update token of a node](#the-github-token-of-a-node)).
3. Your Knoll downloads the release, checks the signature of `SHA256SUMS` and the checksum of the file, and sends `SHA256SUMS`, `SHA256SUMS.sig` and the file to the node through the relay. When the file has no `knoll` binary (an AppImage, a `.deb`, the Windows setup), your Knoll also sends the CLI archive of the node: the updater of the new version.
4. The node checks the signature and the checksum again with its built-in key. Then it installs as usual and restarts.

The files do not need the token of your Knoll: it stays on your Knoll. Knoll never sends a GitHub token to another machine. Trust does not depend on your Knoll: a changed file fails the check on the node. The cost: each upgrade sends the release file through the relay, and your Knoll must stay online until the node has the file. Your Knoll keeps the last checked release in `~/.knoll/release-files/<version>/`, so that the next node of the same platform does not download it again.

Limits:

- A Homebrew node downloads the release itself. With a tap that downloads with a token, it needs its own token (see below), and its refusal says so.

### The GitHub token of a node

Each machine keeps its own optional token, and only that machine uses it. Set it in **Settings**, **Updates** on that machine (`update_token` in its `config.json`), or in `KNOLL_RELEASE_TOKEN`. The node uses it for its own checks, and Homebrew uses it for `brew upgrade`. Knoll cannot set the token of another machine, and it never sends a token to another machine. Other people can read a token that goes through a relay. A node without a token upgrades with the release files of your Knoll (see above).

The relay operator upgrades the relay host on the **Relays** page (**Upgrade relay**) or with `knoll relay upgrade`, and a relay host process also with **Upgrade** in the row of its node. Every node and user loses the relay for a short time while it restarts. The relay host runs the same upgrade as a node:

- Your Knoll offers its release files (`POST /api/v1/profiles/{name}/relay/api/v1/admin/upgrade` adds `version` and `from_hub`), and sends them with `PUT /api/v1/admin/upgrade/files/{name}?version=` when the relay host cannot read the releases.
- Without the files (no local Knoll, or your Knoll cannot read them either), a relay host without a token answers `needs_token`. Set a token on the relay host itself (**Settings**, **Updates** on that machine, `update_token` in its `config.json`, or `KNOLL_RELEASE_TOKEN`), then select **Try again**.

**A relay that cannot install by itself.** A relay service with `ProtectSystem=strict` or `NoNewPrivileges=yes` cannot write its binary or use sudo. Then **Upgrade** on the **Relays** page (and in the relay **Settings** tab) can go through a node on the same machine. Knoll uses the node only when all of these are true:

1. The relay status (`GET /api/v1/admin/update`) has `relay_host`, a method that does not install (`none`), `machine` and `unit` (for example `knoll-relay.service`).
2. Exactly one node has the same `machine` in its update status, and `unit` is in its `restarts`. The same node through two profiles counts once.
3. You may upgrade that node, it is online, and its own update method installs.

`machine` is an HMAC of `/etc/machine-id` (Linux only), so the raw id stays on the machine. `unit` is the systemd system service of the relay process. Then the confirm of the node upgrade opens ("This also upgrades and restarts the relay on <node>"), and the node upgrade job replaces the binary and restarts the relay service. In all other cases, **Upgrade** asks the relay host itself, and the dialog shows its reason.

Systemd units for `knoll serve` need `Restart=always` (or `Restart=on-failure`), so that the new binary starts after the update:

```ini
[Service]
ExecStart=/usr/local/bin/knoll serve
Restart=always
```

## The `knoll update` command

```sh
knoll update --check            # show the installed and the newest version
knoll update                    # ask, then install
knoll update --yes              # install without a question
knoll update --channel beta     # use the beta channel once
knoll update --version 0.3.1    # install this version, also an older one
```

An update of the `.deb` restarts `knoll.service`, and an update of a system install restarts its services. Then `knoll update` asks the running Knoll for its jobs: before the question, and again after the download. It refuses while a job runs or waits that the restart cancels, also with `--yes`. It waits at most 6 hours from the first refusal. After that, the next try runs, and the restart cancels the jobs: the command names them before the question. It also names a job that runs, or waits in the queue, for more than 6 hours, because no update waits for such a job. When Knoll does not answer within 5 seconds, or has no job list, the command tells you, and the update goes on. It asks only the Knoll of this machine, so a relay that does not answer changes nothing.

`knoll update` cannot stop new jobs: the restart cancels a job that starts after the second look. It also cannot see the jobs of a service that has another home folder. For a system install, it cannot know if one of the restarted services is the running Knoll. So it refuses for the jobs of a `knoll serve` in a terminal too, although the update does not restart that Knoll. The other installs do not restart Knoll, so they do not wait.

After the update, `knoll update` tells you when a `knoll serve` runs on this machine. Restart it (or its service) to use the new version. For a release archive and a Homebrew formula, the version that runs stays as a hidden file, so that the next update can go back to it (see [Another version on the disk](#another-version-on-the-disk)). A system install and a `.deb` do not keep it.

## Security

Each release has `SHA256SUMS` and `SHA256SUMS.sig`, the ed25519 signature of `SHA256SUMS`. The public key is built into Knoll. Knoll installs a file only when both of these are true:

1. The signature of `SHA256SUMS` verifies with the built-in key.
2. The SHA-256 of the downloaded file is the one in `SHA256SUMS`.

Knoll also starts the new `knoll --version` before it installs, and installs only when it reports the expected version.

The updater of the new version is a file of the new release, but the trust stays in the installed version: the installed manager checks the signature of `SHA256SUMS` and the checksum of the archive with its built-in key, before it reads the release mark or starts the binary. A key in the new version has no effect on this check. A release without `SHA256SUMS.sig` cannot be installed by the updater.

Homebrew downloads the formula or cask file itself and checks it against the checksum in the tap. Knoll runs `brew upgrade` only when the signed `SHA256SUMS` of the new release lists that file, and checks `knoll --version` after the upgrade. When a tap downloads with a token (the private mode of the tap), Knoll gives Homebrew the update token as `HOMEBREW_GITHUB_API_TOKEN`. It never puts the token in a command line.

### Security of the root steps

The [root helper](security.md#the-root-helper) does every root step of an update. It trusts no file of the caller: it copies the release file into a root-owned folder and checks the copy with the release key that is built into the helper. A release build of the helper never trusts a test key. It installs only a `knoll` package or a binary at a path of its config, and never an older version. See [Security](security.md#the-root-helper) for the list of operations and the residual risk.

Later: an APT repository, so that `apt upgrade` and unattended upgrades also update Knoll.

## GitHub token and mirrors

The Knoll repository is public, so update checks and downloads need no token. Without a token, GitHub allows 60 API requests an hour for each IP address. Many machines behind one address can reach this limit. Then **Settings**, **Updates** shows a token field. A token is optional: it raises the limit, and it reads a private fork or mirror. The token is saved in `~/.knoll/config.json` (mode 0600). The API never returns it, only `update_token_set`. Without a saved token, Knoll uses `KNOLL_RELEASE_TOKEN`.

A node that cannot read the releases upgrades with the files of your Knoll (see [A node without a GitHub token](#a-node-without-a-github-token)). For its own checks, a node can have its own token, set on that machine (see [The update token of a node](#the-github-token-of-a-node)).

`KNOLL_UPDATE_BASE` reads releases from a mirror in place of GitHub, with the same layout as `KNOLL_RELEASE_BASE`: `<base>/latest/download/` for the newest version and `<base>/download/v<version>/` for one version. The den images are in `<base>/download/images-<image version>/`. The mirror must serve `SHA256SUMS`, `SHA256SUMS.sig` and the release files. Knoll reads the version from the file names in `SHA256SUMS`. The channel does not apply to a mirror: the mirror decides what `latest` is. The token is also sent to the mirror.

## Offline nodes and relays

Knoll contacts only GitHub (or `KNOLL_UPDATE_BASE`) for updates. The one exception: a node that cannot read the releases gets the release files from the Knoll that started its upgrade, through the relay. Mode **Off** makes no network call. A node without internet works as usual: the check fails and Settings shows the error.

## Downloads

Downloads go to `~/.knoll/updates/<version>/`. An interrupted download continues where it stopped. When Knoll starts, and at each `knoll update`, it removes the downloads of older versions and of the installed version. The `.deb` of a newer version stays until you install it.

## API

Local hub only, with the local token. A relay does not serve these endpoints.

| Method | Path | Answer |
|---|---|---|
| GET | `/api/v1/updates` | `model.UpdateStatus` |
| POST | `/api/v1/updates/check` | `model.UpdateStatus` after the check |
| POST | `/api/v1/updates/apply` | `model.UpdateStatus` at once; poll `GET` while `state` is `downloading` or `installing`. 409 for a folder that Knoll cannot write, a job that runs or waits and that the restart cancels (`conflict`, the message tells which job), and a relay host. When a job starts during the download, `state` is `error` and `error` has the reason. The download stays, and `state` is `ready` when the job ended. `waits_until` is the end of the wait, after a refusal. `no_restart` is true when an update restarts no Knoll, so it does not wait. |
| GET | `/api/v1/updates/releases` | `model.LatestReleases` `{stable, beta, checked_at, error}`: the newest version of each channel, read with the token of this Knoll (kept 30 minutes). 404 without an updater. |
Remote upgrades use `POST /api/v1/upgrade` on the Node API (action `upgrade`) and `POST /api/v1/admin/upgrade` on the relay (operator). Both run the same upgrade as `POST /api/v1/updates/apply`. For a relay node and for the relay host of a profile, the local hub adds `{version, from_hub: true}`; the relay host takes the files with `PUT /api/v1/admin/upgrade/files/{name}?version=` (operator, relay feature `update_token`). A node whose check fails answers `hub_files`, and the hub sends each file with `PUT /api/v1/upgrade/files/{name}?version=` (action `upgrade`). See [ARCHITECTURE.md](ARCHITECTURE.md#versions-and-upgrades). A Homebrew formula, a Homebrew cask (feature `upgrade_cask`, see [The desktop app from Homebrew](#the-desktop-app-from-homebrew-cask)) and a `.deb` or system install with the root helper upgrade remotely as one job, then restart. A `.deb` or a system install that needs a password, a container, and a cask in the cases of that section answer `manual_update` with the reason and, for the CLI, the command: `needs_token` when a GitHub token removes the reason (also for a release source that needs one), `root_setup` when root access does.

## Test builds

Release builds trust only the key in `internal/update/release_pub.key`. To test the updater without a release, build with `UPDATETEST=1` (Go build tag `updatetest`). Such a build trusts the public key in `KNOLL_UPDATE_TEST_PUBKEY` in place of the release key. `scripts/release.sh` refuses `UPDATETEST=1` and stops when a release binary contains the test key code.

1. Make a test key: `go run ./internal/update/signtool keygen > /tmp/testkey` (line 1 is the private key, line 2 the public key).
2. Build two versions: `UPDATETEST=1 VERSION=v0.3.90 DIST=/tmp/a scripts/dist-cli.sh`, and the same for `v0.3.91` into `/tmp/b`.
3. Make a mirror of `/tmp/b`: write `SHA256SUMS`, then `sed -n 1p /tmp/testkey | go run ./internal/update/signtool sign SHA256SUMS > SHA256SUMS.sig`. Serve it as `<base>/latest/download/`.
4. Run the old build with `KNOLL_UPDATE_BASE=<base> KNOLL_UPDATE_TEST_PUBKEY=<line 2> KNOLL_HOME=<temp dir>`.

To test a release prepare of the den images, make the mirror with `scripts/test-mirror.sh`. It writes the images release with the image files, the manifest and a signed `SHA256SUMS`, and serves them. See [Releasing](releasing.md#test-mirror).

For the desktop app, also set `KNOLL_DESKTOP_TEST_HIDDEN=1` (no window, and a separate single-instance key, so the test never reaches the app you use). `KNOLL_UPDATE_HEALTH_TIMEOUT` (a Go duration) shortens the wait for the new version. An updatetest build of the version in `KNOLL_UPDATE_TEST_BROKEN` refuses to start its server: the rollback test. `KNOLL_UPDATER_SNAPSHOTS=<dir>` makes the macOS progress window write a PNG of each step there, without a window. With `KNOLL_UPDATE_TEST_MARK=1`, an updatetest updater adds `· updater <its version>` to each step label, so the window and the run file show which updater ran. An updatetest build of the version in `KNOLL_UPDATE_TEST_BROKEN_UPDATER` exits at once at `knoll update run` (after `--protocol`): the fallback test. The updater then starts the new app with `open -n -g -j` and passes the `KNOLL_` and `HOMEBREW_` variables.

`TestProgressWindowSnapshots` (macOS) draws the progress window offscreen for a download, the install, a success and two rollbacks, in light and dark mode. `KNOLL_TEST_WINDOW_SHOTS=<dir>` keeps the PNGs there.

The root helper runs as a service. An updatetest build of the helper reads the test key from `KNOLL_UPDATE_TEST_PUBKEY` in its service environment (`knoll root-helper install --env`), else from `/etc/knoll/update-test-pubkey`. A release build reads neither: `scripts/package-linux.sh` stops when the release `knoll` contains the test key code. To test the helper next to a real one, install it with its own `--config`, `--socket`, `--exe` and `--service` (a `knoll-root*` unit), and point Knoll at it with `KNOLL_ROOT_SOCKET`.
