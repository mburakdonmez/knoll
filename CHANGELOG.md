# Changelog

All important changes to Knoll are in this file. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and Knoll uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **Settings**, **Host a relay** has fields for the listener, the public URL, the trusted proxy and the routes URL of the relay in this process. **Save** starts the relay again. `PUT /api/v1/settings` takes `public_url`, `routes_url` and `trusted_proxy`.
- `config.json` takes `trusted_proxy` and `plans` (`on` or `off`). `docs/relay.md`, "Options in config.json", lists each option of a relay with its flag, its environment variable and its key.
- The desktop app asks "Quit Knoll and stop the relay?" when you quit it while it runs a relay. It does not ask at a logout, restart or shutdown, at a signal, or when an update restarts it.
- The desktop app starts again after a crash while it runs a relay, at most one time a minute. A **Force Quit** counts as a crash. See `docs/desktop-app.md`, "Run a relay in the app".
- macOS: `knoll move-server --to app` moves the server of the launchd service into the desktop app, with its options, relay, nodes, dens and secrets. `knoll move-server --to service` is the way back. See `docs/relay.md`, "Run the relay in the desktop app".
- macOS: while the launchd service of `install.sh --service` is installed, the desktop app waits for its server and uses it. Before, an app that started first at login took the port of the service. When the service is not loaded, the app runs the server itself, but only when `config.json` has the options of the service. Else the window names the missing options. When you remove the service, quit Knoll and open it again.

### Changed

- Only one Knoll server can use a state folder (`KNOLL_HOME`). A second one waits at most 10 seconds for the first one to end, then it stops with a clear error. Before, two servers with two ports shared one database.
- macOS does not slow the desktop app down any more while its window is hidden (App Nap).
- The terminal of a gVisor den does not use a TTY of the engine any more. It needs `script` of util-linux in the den, as in the Knoll images. A den from an own image without it has no terminal on OrbStack: Knoll says so and gives the other ways. On other engines nothing changes for such a den. See `docs/runtimes.md`, "Terminals in gVisor dens".

### Fixed

- A terminal in a gVisor den can block OrbStack 2.3.2. Then no container of that engine accepts a command or a start until OrbStack restarts. Knoll now opens these terminals in a way that does not have this effect.
- A closed terminal does not leave its shell in the den any more. The shell and the program in front get a hangup, as with a closed terminal window, also when Knoll stops or the client leaves while the terminal opens. A new node name or default runtime does not end it. Programs with `nohup` or `setsid` and tmux sessions stay. Before, the shell ran until the den stopped.
- Knoll reads the keys `routes_url`, `relay_ports` and `builtin_engine` of `config.json`. Before, it ignored them, although the docs name them. Look at these keys in your file before you update, because they apply now.
- A change on the Settings page does not write the value of a flag or an environment variable into `config.json` any more. It also does not start the relay again when no option of the relay changed.
- **Update to vX…** and **Share this machine with a team…** in the tray menu open their section of the Settings page. Before, the page opened at its top.
- **Update now** works for the Linux AppImage, also from 0.3.3 and older. Before, the updater started the new version when it checked it, and the old version came back after the next quit.
- In mode **Auto**, the quit of a desktop app that runs a relay does not install a downloaded update. Only the relay operator updates a relay host. **Settings**, **Updates** now says so for Homebrew and the `.deb` too.
- A second save of an open file in the file browser no longer says that the file changed in the den when nobody changed it. This occurred with the gVisor runtime in folders outside `/home/knoll`, when the den used many other files between the two saves. It also applies to a save through a link.
- A command that waits for a runtime or for jobs, for example `knoll runtime install` or `knoll den create --prepare`, now sees Ctrl-C and SIGTERM from its start. Before, a Ctrl-C directly after its first line got lost, and it ignored SIGTERM. SIGTERM now ends it with exit code 143, and the work goes on in the background. After the answer yes to the question if Knoll cancels an install or a start, Ctrl-C and SIGTERM also end the command.
- Windows: when an update of `knoll serve` in a terminal fails because the new version hangs at its start, the updater ends the new version, and the old version answers again. Before, the new version kept the port. This works for updates from this version to a later one (#138).
- Windows: Ctrl+Backspace at a hidden question deletes the word before the cursor. Before, it put an invisible character into the password (#138).
- Ctrl-C and SIGTERM end a command that reads its input from a terminal or a pipe: `knoll den input <den> type --file -`, `knoll den exec -i`, `knoll den cp -`, `knoll fs cp -`, `knoll den import -`, `knoll secret set`, `knoll login --password` and the passphrase commands of `knoll admin secrets`. The exit code is 130 or 143, and nothing changes in the den or on the node. The one exception is a copy to a link: it writes directly into the file behind the link, so an upload that breaks off can leave a part there. Before, the command waited for the end of its input, also after a second Ctrl-C. In a pipeline, Ctrl-C could send the half input as a complete one. When the signal comes after the end of the input, `cp -` and `import -` say that they sent all of it and that the file or the den can be there.
- `knoll node upgrade`, `knoll relay upgrade` and `knoll upgrade --all` end when the target goes back to its old version, and show the reason. Before, they waited 15 or 20 minutes and then said that the target did not come back. When this machine goes back, `knoll upgrade --all` shows the reason too.
- **Retry** of jobs that need each other does not block the runtime any more. Before, the image job could wait for the install while the install waited for the image job (#102).
- The end of an old image job does not delete the file of another one. **Retry** of an old job answers 409 while a newer job does the same work, and **Retry** of a canceled image load downloads the image again. Docker and the built-in runtime can prepare the same image at the same time (#112).
- A stop of Knoll and a change of the settings wait at most 2 minutes for an image load that the engine does not end. Then Knoll leaves the load to the engine (#121).
- A canceled gVisor update, install or start of the built-in runtime shows as canceled, not as failed. When a stop of Knoll or a change of the settings interrupted the automatic gVisor update, the next start does it again (#108).
- A `DOCKER_HOST` without a scheme works as in the Docker CLI: `localhost:2375` is `tcp://localhost:2375`. A `DOCKER_HOST` or a `DOCKER_CERT_PATH` that Knoll cannot use does not hide the other Docker engines and the built-in runtime any more, and the Docker card shows the error of `DOCKER_HOST` (#113).
- A lower size cap of the activity log removes only the oldest entries, down to 90 % of the new cap. Before, the node removed about the same number of entries two times. So a cap below half of the size could delete almost the complete basic log.
- Two retention checks at the same time do not remove newer entries of the activity log any more. An entry with a wrong old time, for example after a change of the clock, does not remove a newer entry any more.
- The removal of many entries of the activity log does not stop new entries for seconds any more. It takes the entries out of the log in one step, and deletes them from the disk in small parts. **Verify** gives a correct result also during a removal and after Knoll ended in it.
- Two changes of the activity log settings of one den at the same time both stay. Before, one of them could get lost.
- `type_text`, `press_keys`, `knoll den input` and typed secrets do not lose ASCII characters that the keyboard layout of the den does not have, for example `^` with the layout `de` or `ctrl+c` with `ru` alone. Such a character needs `python3` in the den, else the call fails before the first key. Before, an app could lose it, and Knoll reported success. See `docs/agents-mcp.md`, "Characters outside ASCII" (#136).
- In the typing modes `fixed` and `human`, the keys do not come faster than the selected wait on a fast computer. Before, Knoll subtracted a fixed time for each key, so in a gVisor den a wait of 25 ms or less gave no wait at all (#136).
- A secret that is too long to type gets this reason. Before, the error said that it has characters that cannot be typed (#136).
- File browser: the list ignores keys with Alt. Alt+Home opens the home page of the browser on Windows and Linux. Before, it selected the first file (#136).

## [0.3.3] - 2026-12-29

### Before you update

**Do other machines use your relay? Then set its address first.** A relay without an address (`--relay-listen`, `KNOLL_RELAY_LISTEN` or `relay_listen` in `config.json`) listens on `127.0.0.1:7780` after this update: only its own machine can connect. Its relay ports and its routes ports use the same host, so they close too. A proxy on the same machine that connects to `127.0.0.1` continues to work: then you need these steps only when other machines use the relay ports. A relay with an address does not change. The server image and the compose files set the address.

1. On the machine of the relay, stop Knoll.
2. Set `"relay_listen": "0.0.0.0:7780"` in `config.json`, or start Knoll with `--relay-listen 0.0.0.0:7780` each time. The relay uses plain HTTP: put a proxy with HTTPS in front of it, or use it only in a network that you trust.
3. Start Knoll again, and update.

Do this before you update the relay from another machine (**Upgrade relay**, `knoll relay upgrade`). After the update, that machine cannot connect, so it cannot repair the address. A return to version 0.3.2 keeps the relay closed, because the address is saved. To open it, set the address on its own machine and start Knoll again.

**On each machine:**

1. Wait until no job runs: `knoll job ls` for each node. Do not start a den clone **into** a node while that node updates. Versions 0.3.1 and 0.3.2 do not wait for it, and the restart ends the clone.
2. Do not cancel the update job after the updater started. Version 0.3.1 or 0.3.2 can then stay in the state `installing`, and the updater goes back to the old version.
3. Make a backup: stop `knoll serve` or the app, and copy the Knoll folder (`~/.knoll`, or the folder in `KNOLL_HOME`). It does not have the files of the dens. To keep these files, run `knoll den export <den>`.
4. Update the relay first, then the nodes, then each computer where you only use the CLI. The dens run on during the update.
5. After the update, start the long-running commands again, for example `knoll mcp` and `knoll den forward`.

**Do you use the Linux AppImage? Do not update it with Update now.** The update of the AppImage does not work: the old version comes back when you quit the app. Download `Knoll-0.3.3-linux-x86_64.AppImage` from this page, quit Knoll, and put the new file in place of the old one.

When you come from version 0.3.1, also read the notes of [version 0.3.2](https://github.com/mburakdonmez/knoll/releases/tag/v0.3.2).

### Security fixes: update now

This version fixes two security problems of medium severity. All versions up to 0.3.2 have them.

1. **A relay could be open to the network** ([GHSA-3v23-3p93-rxw4](https://github.com/mburakdonmez/knoll/security/advisories/GHSA-3v23-3p93-rxw4)). A relay without a listener address accepted connections on all network interfaces from its second start on. The documentation promised only the same machine. An attacker who could reach the machine could sign up on this relay. The server image and the compose files set the address, so they do not have this problem.
2. **A person with read access to one den could block creates and deletes of dens on a node** ([GHSA-hcm6-6x5r-458w](https://github.com/mburakdonmez/knoll/security/advisories/GHSA-hcm6-6x5r-458w)). With some exports of an activity log at the same time, creates and deletes of dens on that node got no answer, for all teams. Dens that run continued to run. Update Knoll on each node: an update of the relay alone does not help.

**After the update, look at `relay_listen` in `config.json`** on the machine of your relay. If it does not start with `127.0.0.1` and you did not choose it, your relay is still open. Knoll cannot know who chose the address, so it does not change it. Stop Knoll, set `"relay_listen": "127.0.0.1:7780"`, and start Knoll again. As the operator of the relay, also look for accounts that you do not know: run `knoll login --relay http://127.0.0.1:7780` on its machine, then `knoll admin users`.

### Before you go back to version 0.3.2

- CAUTION: Version 0.3.2 deletes a temporary den (`--rm`) whose restart did not finish and that does not run. Before you go back, wait until no den restarts, and select **Keep this den** for each temporary den that you need.
- A den that you deleted while Knoll created it can come back in version 0.3.2. Delete it again there.
- A relay without an address stays closed to other machines, because this version saved the address.
- Version 0.3.1 also deletes the dens of a lost link. See the notes of version 0.3.2.

### Check your scripts

- `knoll den create` on a node that is in a team asks where to make the den, when it runs in a terminal. Add `--local`, `--team` or `--node` to a script that a person starts in a terminal. Without a terminal, it only writes a warning to stderr.
- Ctrl-C at a question gives the exit code 130, and SIGTERM gives 143. Before, the exit code was 1 or 0.
- `knoll den expose` without `--persist` ends with exit code 1 when its entrance is gone.
- An export of an activity log that cannot be complete ends with an error and saves no file.

### Main changes

- **A runtime that does not answer** no longer blocks the node, and a delete in that time changes nothing.
- **Stop and delete work during a start.** Before, they waited until the den was ready.
- **Temporary dens are safer.** A failed restart deletes a den only when the runtime confirms that the den did not start. You can also keep a den in the state `error`.
- **Updates go back more reliably** when a new version does not start, and only one updater runs at a time.
- **The desktop app next to `knoll serve`**: **Pop out**, **Sync clipboard** and the file dialogs work.

### Known limit on Windows

`knoll root-helper setup` fails on Windows, as in version 0.3.2: the root helper refuses each user (#138). Updates of the Windows app and CLI do not need it. If the service `KnollRoot` stayed on your computer, remove it as an administrator with `knoll root-helper uninstall`.

The den images did not change after 0.3.1.

### Added

- `knoll den create --local` makes the den on this machine with no team, without a question or a warning.
- API: `GET /api/v1/links?host=true` of a local hub answers `{links, host}`. `host` is the team of this node on the relay in the same process. Without the query, the answer does not change.

### Changed

- A relay without an address (`--relay-listen`, `KNOLL_RELAY_LISTEN` or `relay_listen` in `config.json`) listens on `127.0.0.1:7780`: only its own machine can connect. It saves this address as `relay_listen` in `config.json` and keeps it. When the relay is from an older version, the log has one warning. See "Before you update". For the server image and the compose files, nothing changes: they set the address.
- **Look at `relay_listen` in `config.json`.** Knoll keeps an address that is there already. If it does not start with `127.0.0.1`, for example `[::]:7780` or `0.0.0.0:7780`, your relay is open to other machines, also after this update. An older Knoll can have saved this address. If you did not choose it, stop Knoll, set it to `127.0.0.1:7780`, and start Knoll again. When the file has `[::]:7780`, the log has a warning at each start of the relay. To keep the relay open without the warning, set `0.0.0.0:7780`.
- Knoll does not copy a relay address from a flag or an environment variable to `config.json`.
- `knoll den create` on a node that is in a team asks on a terminal where to make the den, as `knoll den import` does. Without a terminal and with `--json`, it writes a warning to stderr before it makes a local den. The warning of both commands names at most five teams, and `knoll link ls --json` has the rest. The den goes to the same node as before, and stdout and the exit code do not change. A script that a person starts in a terminal has that terminal as its input, so `den create` now asks there: add `--local`, `--team` or `--node` to such a script (#14).
- `knoll den create --team TEAM` has the rules of `knoll den import --team`. When several nodes of the team can create and the command does not ask, this machine gets the den. Before, the command stopped. When no signed-in profile is in the team, it prints the sign-in and the command to run again (#14).
- The MCP tools `create_den` and `import_den` say in their result when the den is local on a node that is in a team, and how to choose a team node (#14).
- `knoll den create` names the team and the relay of a team den on stderr. The question for the node marks this machine (#14).
- Ctrl-C at a question gives the exit code 130, and SIGTERM gives 143. Before, the exit code was 1, or 0 at the question that cancels the install or start of a runtime. The exit codes of the answer no stay the same. See `docs/cli.md`, "Questions" (#15).
- The export of an activity log reads the log in pages. An export that cannot be complete now ends with an error and not with a short file. For example, the node can remove entries before the export reads them.

### Fixed

- The status of a den image goes from building or loading to ready when its job ends. Before, it could show `missing` for a moment, although the image was there. While the runtime answers late, the node info also knows the last build or load, and it does not show an image that was removed (#59).
- A Docker engine that takes calls and does not answer them, for example an engine that hangs or an SSH tunnel whose other end is gone, no longer blocks the node. Knoll waits only some seconds for it. The den list and the dens of the other runtime continue to work. The dens of this engine show "The Docker runtime does not answer.", and the Docker card shows **No answer**. When the engine answers again, the dens have their real state again after about 10 seconds, or about 30 seconds after a lost connection. The same applies to the built-in runtime (#74).
- While the Docker engine in use or the built-in runtime does not answer, or answers with an error, for example while the Docker app is paused, a delete of a den in this runtime answers with an error and changes nothing. Before, a delete could remove the den from Knoll only, and its container came back later as a local den. `knoll den rm --forget` still removes the den from Knoll only (#74).
- A delete of a den while Knoll starts, stops or updates its runtime answers with an error, and tells you to wait. Before, it removed the den from Knoll only, and the den came back later as a local den (#74).
- At its start, Knoll does not start a built-in runtime that hangs (#74).
- `knoll serve` deletes the dens of a removed link when their runtime answers again. Before, a den whose runtime did not run stayed until the next start (#74).
- `knoll runtime stop builtin` stops a built-in runtime that does not answer, and its card shows **Stop**. Before, the command did nothing on Linux and Windows (#74).
- When `/var/run/docker.sock` is a link to another Docker socket, Knoll asks this engine one time and not two times (#74).
- **Check again** on the Docker card, `knoll runtime refresh docker` and `knoll runtime default docker` stay in the engine in use when it has dens. Before, they went to the first engine that answered, and the dens showed **In another engine**. A custom endpoint and `DOCKER_HOST` still win, and **Use this endpoint** goes to another engine (#75).
- The den list and the den page in the UI tell why a den shows stopped when its runtime does not run or does not answer (#74).
- When the root helper refuses a user, Knoll always says that the helper does not allow this user yet. Before, it sometimes showed "write: broken pipe" (#64).
- `knoll den expose` without `--persist` ends with exit code 1 when its route, relay port or connect entrance is gone: after a removal in the UI or with `knoll den forwards rm`, or together with its den, node, team or creator. Before, the command continued to run and printed nothing. The error of a lost connection to the relay has another text. The relay needs this version too: with an older relay, the command still does not see the removal (#40).
- A route, relay port or connect entrance without `--persist` goes with its den, node, team or creator, as a persistent one does. Before, the relay kept it until its command ended (#40).
- When you change the mode of a route, relay port or connect entrance with `PATCH /api/v1/entrances/{ref}`, the answer has the new mode. Before, it had the old mode (#40).
- A den port that `knoll den forward` or the UI enabled is removed after a restart of the hub too, when its forward does not come back. Before, it stayed enabled. This also applies to a stopped ephemeral forward, and to a command that was killed (#29).
- The end of a forward on this machine keeps the den port while a den entrance (`--into`), a route, a relay port or a connect entrance uses it. The hub removes the port after the last one ends. A port that you enabled, named or marked HTTP while the forward runs stays (#39).
- `knoll den create`, `knoll den import` and the MCP tools know that the own node of a relay host is in a team. Before, they made a local den there with no warning (#14).
- `knoll den import --team` stops when Knoll cannot read the links of this node. Before, it could select a team with the same name on another relay (#14).
- `knoll den import --team <id>` does not wait for another relay when the current profile shows the team. Its errors have their code, for example `(not_found)` (#14).
- `knoll den import` says when `knoll serve` does not use a profile because its relay uses plain HTTP. Before, it said that the relay did not answer (#14).
- `knoll login` and `knoll link` keep the percent codes in the path of a relay URL. Before, they decoded them. A URL that an older version saved stays decoded, so a link and a profile of one relay can show as two relays. To repair this, sign in again with exactly the URL that `knoll link ls` shows for the link. Quote it for your shell when it has special characters (#14).
- Ctrl-C and SIGTERM end a command at once when it waits at a question. Before, a command that asked for an email, a password, a passphrase, a secret value or the name of a secret waited until Enter or Ctrl-D. The terminal then shows again what you type, also after a hidden password and after the password question of sudo. Text that you typed without Enter does not go to your shell. A hidden question also hides your input after `fg`, when you pushed Ctrl-Z or started the command with `&` (#15).
- A change of **Node name** or **Default isolation** in the settings starts the node part of Knoll again and cancels its jobs. A job that started or waited at that moment could fail with "the node is shutting down". Now Knoll cancels it, as the other jobs. Some jobs can still show as failed after that, for example a gVisor job (#81).
- A call that is in progress during such a change and comes too late can get the error "The node changes its settings or stops. Try again.". Before, it could get "sql: database is closed" (#81).
- A recording that started at the moment of such a change could run on, but the den did not show it, and its file stayed on the disk. Now the recording continues in a new part after the change, or its start gives an error and leaves no file (#81).
- A den entrance whose target den on the same node is deleted shows "Den X is gone" and closes its listener, also when you change or start the entrance at that moment. If you make the entrance at that moment, you can also get an error. Before, it could show "Port N is not enabled on den X" or **listening** for about 3 seconds. The same applies when the target is a clone that you delete during its copy.
- When you delete the target den of a stopped den entrance after a restart of Knoll, the entrance shows the id of that den. Before, it showed "Den  is gone" without a name.
- Two updaters that start at the same time cannot run together any more. The updater holds a lock of the operating system. Before, a second updater could remove the new lock of the first one. The updater of the new version does this, so it works from the update to this version on. When the updater cannot start, for example because it cannot lock its file, **Update now** names `updater.log`, which has the reason. This works from the first update after this version (#55).
- When you cancel the update job after the updater started, the update state follows the updater to its end. After a failure, **Settings**, **Updates** shows the reason, and **Update now** works again. A successful update restarts Knoll also after the cancel. Before, the state stayed `installing` until a restart of Knoll, and the updater put the old version back, because nothing answered its restart request. This works from the first update after this version (#38).
- After a failed update of `knoll serve` in a terminal, the result says that the old version runs in the background, with its process id. The log of the update has the command that stops it. The terminal also tells it before the server ends. This works from the update to this version on. See `docs/updates.md`, "The old version in the background" (#87).
- When you stop `knoll serve` in a terminal during its update (Ctrl-C or SIGTERM), the updater installs the new version and does not start Knoll. The terminal and the result tell it. Before, the updater put the old version back and started it in the background. This works from the first update after this version, and in the update to this version after the restart of the server (#87).
- When you start `knoll serve` while an updater installs, the new process keeps the file that the updater installs. Before, it removed the file, and the update failed. This works from the first update after this version (#87).
- When an install fails before the restart of the server, the updater leaves the server alone, and the result says that it still runs the old version. The same applies when the server did not restart and still answers with the old version. Before, the updater stopped a `knoll serve` that worked and started the same version in the background. This works from the update to this version on (#87).
- When a new version hangs and ignores its stop, the updater on macOS and Linux kills it before it starts the old version. Before, the new version could keep the port, and no Knoll answered. This works from the update to this version on (#87).
- Releases: a job that gets no runner, or that is skipped, stops the release before the approval request. Before, the job `dry-run` started although an installer test did not run. **Re-run failed jobs** starts the job again (#85).
- Releases: the tags and the Homebrew tap commit have the tagger of the last release tag as their identity. Before, they had the author of the last commit, so a release from a Dependabot commit had the wrong tagger, and the next release stopped. A release that is not published also stops when its tag exists already without the release email (#86).
- An update of a node waits for a den clone that the node receives, with the same limit of 6 hours as for its other jobs. Before, the restart ended the clone. The target node now shows the clone as a job, and you can cancel it there. While an update installs, the node refuses a new clone, and the source den runs as before. The target node needs this version: its next update after this one is the first that waits (#37).
- A clone to another node tells why it ended when the target node canceled it, changed its settings, or got no data for 10 minutes. Before, the error could be "io: read/write on closed pipe" (#37).
- An incoming clone that ends while the runtime makes its container leaves no container on the target node (#37).
- A clone to another node that ends while the runtime of the target node is slow leaves no copy of the home on the source node. Before, the copy could stay until the next start of Knoll (#37).
- When the runtime of the source den gives no data for 11 minutes while Knoll sends a clone to another node, the clone fails with this reason. Before, the job ran until you canceled it, and an update of the source node waited for it. When a runtime hangs at another step, cancel the clone (#37).
- After a cancel on the target node, the job on the source node ends in about 30 seconds. When the runtime of the source den hangs, it ends after 11 minutes without data (#37).
- A clone to another node does not fail with "no call and no byte for 10m0s" when the target node needs longer than 10 minutes to load or pull the image. A second clone that waits longer than 10 minutes for the image load of another clone still fails with this error (#37).
- A clone that finishes while the target node changes its settings stays. Before, both nodes could show it as done, and the target node then removed it (#37).
- The calls of an incoming clone use the link of its prepare, and the target node checks the source den id and the source node id. An abort of a clone that runs already gets an error, and the clone keeps its tags (#37).
- **Image updates** in the mode **Auto**: when Knoll stops or crashes while it downloads or loads the new den images, the next start queues the images that are still outdated. Before, they stayed outdated until you updated them, or until the next version. This includes an image that failed or that you canceled in the interrupted update. When all jobs of the update ended, Knoll does not try again until the next version, as before (#97).
- An update goes back to a version that ran before when the new version does not start, also when another version is on the disk already. This happens after `knoll update`, or in mode **Auto** with `knoll serve`, when you do not start Knoll again. Before, **Update now** kept the new version as the old one, and after a failed start no Knoll answered. Now an update keeps the version that it replaced as one hidden file next to the binary (`.knoll.previous`, about 50 MB, for Homebrew in `~/.knoll/updates`). Two Knolls with two home folders and one binary both use it. A failed install puts back the version that was on the disk. When only the new version is on the disk and Knoll has no copy of another version, the update goes on, and its log says before the restart that there is no way back. This works from the update to this version on (#118).
- After mode **Auto** installed a version, **Update now** and `knoll node upgrade` check that the new version answers, and go back when it does not. Before, they only restarted Knoll. This works when this version, or a newer one, runs (#118).
- `install.sh --uninstall` and `install.ps1 -Uninstall` also remove the kept older version next to the binary (#118).
- A relay with billing on sends no client telemetry to Stripe any more. Before, the Stripe library sent the time, the duration and the result of the last call, the operating system and CPU type of the relay, and a random telemetry ID. This data went only to Stripe, and it had nothing about teams, users or dens. The library kept the ID in the file `stripe/telemetry_id` in the config folder of the user (`~/.config`, on Windows `%APPDATA%`). Knoll does not use this file any more, and you can delete it (#80).
- The help of `knoll node rm`, the dialogs that remove a node, the docs and the skill for agents say what happens to the dens of the node: they stay on the machine until its owner deletes them there, for example with `knoll link rm`. Before, these texts said that the node deletes the dens. The help of `knoll admin teams delete`, and the questions of `knoll team rm`, `knoll admin teams delete` and `knoll admin users delete`, had the same mistake (#62).
- The desktop app next to a `knoll serve` that already runs: **Pop out**, **Sync clipboard**, the save and folder dialogs, links to the browser, the state of the `knoll` command, **Start Knoll when you log in** and **Open Login Items** work. Before, they failed, for example with "no such endpoint". This also works with an older `knoll serve`. The window then uses an address of the app, `127.0.0.1` with the port of the server + 1 (`7778` by default), or a free port. The theme and the display preferences of the window start with their defaults there one time.
- UI: the create form of **New den** says that a den on this machine is local when this machine is in a team, as the import form does. On a relay host, both forms also know the team of its own node. The note names the group of a runner as the **Runner** list shows it, and shows `http://` for a relay with plain HTTP. Before, the create form said nothing, and a relay host had no note in either form (#94).
- UI: the controls of the top bar do not cover each other and do not leave the screen, from 320 px, also with an update, with jobs and with long names. On a phone screen they go to a second line when they do not fit. The same applies to the relay UI, where the name of the current team stays readable. A click on the update button, or a link to **Shared with**, shows that part below the bar (#56).
- UI: a long den name in the title of a dialog breaks, so it does not make the dialog scroll sideways on a phone screen. In **Add an entrance**, the route options, the direction of a den entrance and the choices of **Who can use it** also fit the screen (#68).
- UI: the **Ports** tab shows the full address of a relay port on a phone screen. A route at its limit shows a part of its address, and its **Open** button works. Before, the state of the entrance could leave no room for the address and cover **Open**. Now the state goes to the next line when both do not fit on one line (#68).
- A den that you delete while Knoll creates it does not come back. Before, the runtime could make the container after the delete, and the den was in the list again as `stopped` after the next start of Knoll. Knoll now removes such a container and its volume, also after a restart. The same applies to a clone, an import and a temporary den (#120).
- A stop or a delete of a den ends a start or a restart of the same den that runs. Before, it waited until the den was ready, for up to 3 minutes for a desktop den, so a den that did not become ready could not be stopped. The start or restart ends with an error that names the stop. While the runtime itself starts or stops the container, the stop waits for this step, at most 17 seconds. In the app and in the notch, **Stop** and **Delete** work while a start or a restart runs (#44).
- A call that waits for other work on a den, for example a stop during a delete, ends when its caller goes away, and it does nothing later (#44).
- A restart of a den with **Delete when stopped** deletes the den only when the runtime answers that the den did not start again. Before, Knoll could delete the den and its files when the runtime was slow or silent, when the connection to it ended, or when Knoll stopped or crashed during the restart. Now such a den stays, and you can start, keep, stop or delete it (#44).
- When the caller of a start goes away, or the connection to the runtime ends, and the runtime starts the den after that, the den gets its secrets. This also applies to a new den, and after a restart of Knoll. Before, it could run without them, and nothing showed it (#44).
- You can keep a den with **Delete when stopped** that is in the state `error`: **Keep this den**, the switch, `knoll den set <den> --rm=false`, and the MCP tool `set_delete_on_stop`. Before, the node refused this until the den ran. It now also works while the den starts or restarts, and then the den stays when the restart fails. Where it cannot work, for example while Knoll creates the den, the app turns the two controls off and shows the reason (#43).
- A den with **Delete when stopped** that you remove from Knoll only comes back without this setting when its runtime is used again. Before, Knoll deleted it with its files when its container did not run (#43).
- Secrets that you attach while Knoll creates a den stay attached, and secrets that you detach meanwhile do not go into it. A change of **Delete when stopped** is complete also when its caller goes away, and **Keep this den** also repairs the restart policy of a den that you keep already (#43).

## [0.3.2] - 2026-12-25

### Security fix: update now

This version fixes a security problem of medium severity: [GHSA-m6gr-crv2-4pvp](https://github.com/mburakdonmez/knoll/security/advisories/GHSA-m6gr-crv2-4pvp). A hostile node of a team could take a CLI or MCP command that was for another den or node. All versions up to 0.3.1 have the problem. You are affected when your node list has a node that you do not fully trust.

Do these steps on each computer where you use Knoll:

1. Update Knoll.
2. Restart the local hub (`knoll serve` or the app).
3. Restart the MCP server: start your AI agent again.

Update the relay too. See `docs/security.md`, "Which node a command uses".

### Before you update

1. **Look for running jobs.** Version 0.3.1 does not wait for a build, a download or a load of a den image, or for a den clone. The restart cancels such a job. Run `knoll job ls` for each node, and wait until no job runs.
2. **Make a backup.** Stop `knoll serve` or the app. Then copy the Knoll folder (`~/.knoll`, or the folder in `KNOLL_HOME`) to another place. This folder does not have the files of the dens. To keep these files, run `knoll den export <den>`.
3. **Update the relay first**, then the nodes, then each computer where you only use the CLI. Version 0.3.1 and this version work together, so you can update them one at a time. Your dens run on during the update.
4. **Start the long-running commands again** after the update, for example `knoll mcp` and `knoll den forward`. A process that started before the update uses the old version until it ends.

CAUTION: Before you go back to version 0.3.1, run `knoll link ls`. If it shows a lost link, move its dens with `knoll link move-dens <lost id> --local`. Version 0.3.1 deletes the dens of each lost link at its start, with all files in them. For the same reason, do not start version 0.3.1 with a backup that is older than one of your links.

The den images did not change after 0.3.1.

### Check your scripts

- `knoll den rm` asks before it deletes, when it runs in a terminal. Add `--yes` to a script that a person starts in a terminal. Without a terminal, nothing changes.
- `knoll den stop` with several dens also asks, when one of them is a temporary den (`--rm`).
- `knoll logout` and `knoll profile rm` need `--yes` without a terminal, when they can delete dens.
- The `type` and `keys` calls of one den run one after the other. A typed secret waits at most 30 seconds for the other calls. After that it fails, and Knoll types nothing.
- Characters outside ASCII, and key names that are not standard keys, need `python3` in the den. The Knoll images have it.
- The typing mode `immediate` refuses control characters that have no key. Before, it dropped them.
- A den whose container somebody removed outside Knoll can now show **In another engine**. Then `knoll den rm` refuses it. Use `knoll den rm --forget`.
- **A den name without `--node` can stop.** When a node or a relay does not answer, a den with the same name can be there. Then a command that deletes, sends data or opens the network stops with exit code 1. Give `--node <ref>` in scripts. `knoll node ls` shows the ref. A den id without `--node` works too.
- `knoll den create` and `knoll den import` without `--node` can stop for the same reason.
- `--team` with a slug or a name of several teams stops and lists the team ids. Use the team id in scripts.
- A text that is the id of one den or node and the name of another one stops. Before, the id won.
- An empty node argument or forward id is an error.

### Main changes

- **Knoll keeps your dens.** A missing, empty or old `config.json` does not delete dens any more. Knoll deletes the dens of a node link only after you remove that link.
- **Another Docker engine.** When Knoll finds another Docker engine than before, your dens stay in the list and show **In another engine**. They come back when their engine is back.
- **Move a link to a new relay URL** with `knoll link set-url`, and keep its dens. The relay needs this version too.
- **Typing is reliable.** Characters such as `ü`, `ş`, `Ç` and `€` arrive also when the app is slow.
- **Updates wait for your jobs.** From this version on, an update waits at most 6 hours for a running image job or den clone.

### Added

- UI: a click on the ports badge of a den in a dens list opens the **Ports** tab of that den (#13).
- UI: the address of the den page has the selected tab, for example `/dens/<node>/<den>/ports`. A reload keeps the tab, and **Back** returns to the tab before. On a narrow screen the tab strip scrolls to the selected tab.
- `knoll link set-url <id> <url>`, and **Change URL** in **Settings** → **This machine** → **Shared with**: change the relay URL of a link and keep its dens. The node first makes sure that the new URL is the same relay and team, and it does not send its node token before that. The relay needs this version too, and the new URL must be its `--public-url` (#2).
- `knoll link ls`, and **Settings** → **This machine** → **Shared with**, show the dens whose link is not in `config.json` (a lost link). `knoll link move-dens <lost id> --to <link id>` or `--local`, and **Move** in the UI, move these dens to another link or make them local. All dens must be stopped before a move to another link, and the runtime must know their containers. `knoll link rm <lost id>` and **Delete** delete them. `knoll den ls` shows `lost link` for these dens in the column `TEAM` (#57).
- CLI: `knoll den start`, `stop` and `restart` take several dens, as `knoll den rm` does. They go on after a failure, name each den that failed on stderr, and exit with a non-zero code. With `--json` and two or more names they print one array of the dens that succeeded. With one name the output stays the same (#4).
- CLI: `knoll den rm` has `--yes` (`-y`) (#4).
- `knoll den import --local` makes the den on this machine with no team.
- Runtimes: the Docker card and `knoll runtime ls` show how many dens have their container in another engine than the one in use, and the last endpoint of that engine. **Use this endpoint** selects it (#65).
- `knoll den rm --forget`, **Remove from Knoll only** in the delete dialog, and `forget` of the MCP tool `delete_den`: remove a den whose engine was reset or removed. No files are deleted, and secret values stay in the den. If its engine is used again, the den comes back as a den of this computer only, not in the team. The node needs this version (#65).

### Changed

- CAUTION: Knoll v0.3.1 and older still delete the dens of lost links at their start. Before you go back to such a version, run `knoll link ls`, and move these dens with `--local` or delete them. If you moved dens to another link, delete their activity logs before you go back, because v0.3.1 shows all entries to the new team. When you removed a link with v0.3.1 while `knoll serve` did not run, and then update before the next start, its dens stay and show as a lost link (#57).
- The dens of a removed link whose runtime does not run stay in the list until the next start of `knoll serve` deletes them. `knoll link rm`, `knoll profile rm` and `knoll logout` say so (#57).
- The human-like mode of the keyboard and the mouse has one name, `human`, in the CLI, MCP, the API, the skills and the docs: `--typing human` and `--motion human`. The old names `fuzzy` (typing) and `realistic` (motion) still work as input. Nodes of older versions also work (#6).
- Typing mode `human` waits a little longer before a rare symbol such as `&`, `^` or `+`: a random 20 to 80 ms with the defaults. Letters, digits, common symbols and the pauses keep their timing. The extra wait counts for the limit of 5 minutes (#6).
- Typing characters outside ASCII needs `python3` in the den, and so do key names that are not standard keys, for example `F13`, `XF86AudioPlay` or `Hyper_L`. The Knoll images have it. After such an action, the next one can wait up to 5 s before its first key when it needs the spare keys of the first one. Typing a secret with such characters takes about 5 s longer, because Knoll then removes them from the keyboard map (#49).
- The `type` and `keys` calls of one den run one after the other, also with only ASCII characters. Before, two calls at the same time mixed their texts, and a capital letter could arrive as a small one. After a crash of the node, the old text can go on, and the next one can mix with it. A typed secret waits at most 30 s for the other calls. After that it fails, and nothing is typed (#49).
- Typing: `keys` takes at most 9 keys in one combination, and a number must be a key code from 8 to 255 (#49).
- Typing mode `immediate` refuses control characters that have no key, for example U+0001 or U+0085. Before, it dropped them and reported success. Backspace, Tab, Enter, Escape and Delete still work (#49).
- `knoll link add` and **Share this machine with a team** with a profile refuse a second link to the same team at another relay URL, because it would stop the first link. Another spelling of the same URL renews the link (#2).
- `knoll link rm` and **Stop sharing** show the number of dens that they delete, and say so when the number is not known (#2).
- CLI: `knoll den rm` asks once on a terminal and names every den that it removes. Without a terminal it removes the dens without a question, as before. A script that a person starts in a terminal has that terminal as its input, so `den rm` now asks there: add `--yes` to such a script (#4).
- CLI: `knoll den stop` with several dens asks once before it deletes the dens made with `--rm`. Without a yes it stops no den. If a den that no question named becomes a `--rm` den while the command waits for the answer or stops the dens before it, the command does not stop it and reports a failure (#4).
- CLI: `start`, `stop`, `restart` and `rm` handle a den once when the arguments name it two times (#4).
- CLI: `den start`, `stop`, `restart` and `rm` print control characters, Unicode format characters and line separators in names and errors as escapes, for example `\x1b`. Their questions and output lines cut a name or an id after 64 characters and show `…` there. JSON output is as before (#4).
- `knoll profile rm`, `knoll logout` and **Remove** on the **Profiles** page show the links that go with the profile and the number of dens that they delete. The commands ask first when they delete dens, or when the number is not known. The commands count again before they remove each profile. If a profile has a new link or den, they keep it, report an error and go on with the next profile. `--yes` skips the question. Without a terminal, a sign-out that can delete dens needs `--yes`. A sign-out that deletes no den does not ask. When `knoll serve` does not run, the commands name the links that stay. `knoll logout` reports only the profiles that it removed. Names in the question are quoted, and `knoll link rm` shows the team name as text (#22).
- `--team` of the commands and MCP tools for nodes and dens has one rule when `knoll serve` runs, the rule of `knoll den import`. A slug or name of several teams is an error that lists the team ids: before, a command used the nodes of all of them. A team that Knoll does not know is an error: before, the list was empty. The command also stops when it is not clear which team has a slug or name. Scripts must use the team id, with `--profile` when you have profiles on several relays (with `--url`, a node ref in `--node`). With `--url` to a local hub, `--team` now selects the team: before, it had no effect. Commands that go directly to a relay (`team`, `secret`, `admin` and others) are as before. See `docs/cli.md`.
- In the commands for nodes and dens, with `knoll serve`, `--team` with a value in the form of a team id (16 characters, `0` to `9` and `a` to `f`) finds a team only by its id, also in `knoll den import` and `knoll link add`. Before, it could also find a team with that slug or name.
- A team belongs to one relay URL. If a command stops because several relay URLs have a team with the id, add `--profile`. Two URLs of one relay count as one only when the running Knoll can prove it with a connected link. A message that proposes a team id also has `--profile` when you have a profile on another relay. With `--url`, it asks for a node ref in `--node` then. The warning of `knoll den import` about a local den does the same, and lists each linked team.
- `knoll link add --team` stops and lists the teams when the value is the slug of one team and the name of another. Before, it took the first one.
- `knoll den import --team TEAM` takes the id, the slug or the name of a team when `knoll serve` runs. A team that this node only has a link to has no slug there: use its id or name. If several teams of your profiles and links have that value, or it is not clear which team has it, it stops and shows the ids and slugs. `--profile` limits it to the teams of one profile. An unknown team, or one that is not usable now, is an error. When several nodes of the team can create and the command does not ask (no terminal, `--json` or `-`), it uses this machine, instead of an error, if this machine has a connected link to the team and can create there. If the link and the profile use two URLs, Knoll must also be able to prove that they are one relay. The import line names the team and its relay.
- CLI and MCP: a den name without `--node` is not always sufficient while a node or a relay does not answer, because a den with the same name can be there. Commands that delete stop, and so do `den stop` and `den restart` of a `--rm` den. Commands that send data or open the network stop too, except for a den on this machine. Other commands print a warning on stderr (MCP: in the result) and continue. The message starts with what to give: the den id when it selects only one den, and the node ref. Use `--node <ref>` in scripts. See `docs/cli.md`.
- CLI and MCP: `den create` and `den import` without `--node` stop when the only node that can create is not this machine and a relay does not answer, or another node on which you can create dens is offline.
- CLI and MCP: a den or node argument that is the id of one item and the name of an item on another node stops and lists the choices. Before, the id won. A node ref still wins. Names in these messages are in quotes.
- CLI: all commands print control characters, Unicode format characters and line separators in text of nodes, relays and team members as escapes. JSON and the output of `den exec`, `den shell` and `den logs` are as before.
- CLI and MCP: commands with a node argument refuse an empty one. Before, `knoll node rm ""` could remove the only node.
- CLI: `knoll admin nodes unlink` finds the team by id, slug or name. An unknown team or node is an error before the question.
- CLI and MCP: a command with the id of a forward (not its full ref) prints a warning when a node or a relay did not answer.
- CLI and MCP: in the commands that Knoll proposes, names, ids and refs have only letters, digits and `.`, `_`, `:`, `@`, `%`, `+`, `-`. In place of another value, a message has a placeholder such as `<ref>`, or tells you to give the item a new name. URLs, file paths and values that you typed stay as they are.
- CLI and MCP: a command without `--node` that takes the only node in the list, and that node is not this machine, prints a warning when a relay does not answer. `knoll runtime remove` stops: give `--node <ref>`.
- CLI and MCP: commands with the id of a forward refuse an empty one. Before, `knoll den forwards rm ""` could remove the only forward.
- CLI: when two profiles use two URLs of one relay, the id of a forward of that relay is not unique. Use the ref.
- API: `GET /api/v1/entrances` has an entry in `errors` for each offline node, and on a local hub for each profile or team whose nodes it could not list. `knoll den forwards` prints them on stderr, with the names that `knoll den ls` uses: `node <name> (<ref>)`, `profile <name>` or `team <name> of profile <name>`.
- API: `GET /api/v1/dens` of a local hub has an entry in `errors` for each profile or team whose nodes it could not list. `GET /api/v1/nodes?missing=true` lists them too.
- API: on a local hub, an entry of `GET /api/v1/nodes` with `via: self` has the new optional field `link`: the id of the link that proves it, or `host` for the relay in the same process.
- Docs and the tap README: run `brew trust mburakdonmez/knoll` once before `brew install`, because Homebrew asks you to trust third-party taps.
- Releases: the messages about a published release say whether the release is immutable and whether immutable releases are on for the repository, instead of always saying that they are on.
- Dependency updates for Go, and a new Go base image for the server image.

### Fixed

- After a restart of the engine or of Knoll, a den shows its true state also while Knoll puts its secrets back or deletes its secret files. Before, a den whose container ended or was removed in that time showed **Running** until this work was done: most times for a moment, and up to 30 s or more when the relay or the den answered slowly. No den was lost.
- With another Docker engine in use, Knoll no longer says that the containers of the dens were removed, and no longer deletes the entries of temporary dens. The dens show **In another engine** with a text that tells what to do, and they have their true state again when their engine is back, without a restart (#65).
- A delete of a den while another engine is in use fails and deletes nothing. Before, it reported success, and the container and its files stayed in the first engine. The dens of a removed link wait for their engine (#65).
- A den with the wrong error "the container was removed outside knoll" gets its true state when its container is there. Before, each den needed a `start` or a `stop` (#65).
- An interrupted creation or clone waits for its own engine. Before, a start with another engine ended it there, and its parts stayed in the first engine (#65).
- When the Docker engine in use stops and another engine answers, for example during a restart of the Docker app, Knoll goes back to the first engine when it answers again and no den is in the other engine. It does the same for the engine of the current Docker context when that did not answer before. To the custom endpoint and to `DOCKER_HOST` it always goes back. Before, it stayed on the other engine until a restart (#65).
- An image build, an image download, a clone or an import that fails or is canceled no longer deletes containers and images that you made during the job. It deletes only what it can name as its own. It also deletes nothing in another Docker engine, when the engine in use changed during the job (#65).
- A delete of a den at the moment when the other engine stops, or just after a restart of Docker, deletes the container when its own engine answers. Before, Knoll only forgot the den (#65).
- A delete of a den that started runs to its end, also when the client goes away, and the activity log has its entry (#65).
- A den that was deleted while no engine answered comes back in the same process when its container is found, as a den of this computer only. Its activity log works again, with its entries and its settings. Before, it came back at the next start, in its team, and its log stayed marked as deleted (#65, #69).
- A helper container of a clone no longer counts as a container of a den (#65).
- A den that is created, imported or cloned while its node link is removed is not deleted without a question any more. Before, `knoll link rm`, `knoll profile rm`, `knoll logout` and the UI deleted each den that came while the relay answered. Now a link takes no new den from the start of its removal: the call gets the error "this link is being removed". Knoll deletes only the dens that were there at that time. The commands and the UI send the dens that they counted. If the link has another den, Knoll removes nothing, says so, and names the command that deletes all dens (#61).
- `knoll link rm` without a running `knoll serve` names the dens that it removes. The next start deletes only these dens. A den that comes later, for example because `knoll serve` starts in the meantime, stays as a lost link (#61).
- When Knoll stops while it waits for the relay in a removal of a link, the link and its dens stay. A client that leaves does not stop the removal: after Ctrl-C, the commands say that `knoll serve` continues it (#61).
- A change of the links that comes through a relay does not wait for another change. It gets the error "another change of the links runs. Try again" (#61).
- **Stop sharing** waits until Knoll knows the number of dens that it deletes (#61).
- A missing, empty, old or changed `config.json` does not delete dens any more. Before, the start of `knoll serve` deleted the dens of each link that was not in the file, with all files in them. Now Knoll deletes the dens of a link only after a removal by a user, and `knoll.db` keeps the proof of that removal. The start logs a warning for each lost link (#57).
- The update from a version before node links gives the dens one link id, also when Knoll stops in the middle of it. Before, the next start could delete these dens. A `config.json` from before node links no longer moves dens again after the first migration (#57).
- A `config.json` with a link without an id, or with two links that have one id, gives an error at the start and changes nothing. A `config.json` with only the word `null` counts as empty (#57).
- Typing: characters outside ASCII, for example `ü`, `ş`, `€` or `中`, arrive also when the app is slow. Before, Knoll took each character off the keyboard map a few ms after its key, and an app that looked later got nothing or a wrong character. Knoll reported success. This also applies to `keys` with names such as `udiaeresis`, and to typed secrets. In a text with more than 10 different characters outside ASCII, an app that is busy for more than about 0.25 s can still get a wrong character. In each other text, the app must read its keys in the 5 s after the last key (#49).
- Typing: capital letters such as `Ç`, `Ö`, `Ü`, `Ä`, `É` and `Ñ` arrive as capital letters. Before, they always arrived as small letters (#49).
- Typing: `keys` with a name that does not exist fails before the first key. Before, it pressed nothing and reported success (#49).
- Typing: `keys` with a symbol such as `&` or `/` works in mode `immediate` too. Before, it pressed nothing and reported success (#49).
- Typing: an action that ends in the middle, for example after a cancel or a timeout, leaves no key down. Before, the last key could repeat, and a later text could lose this character (#49).
- The activity log has an entry for each use of a secret in a running den when the node got the value, also after a cancel (#49).
- Typing: a long text with a very short wait does not stop before the end. The node now counts the time that each key takes, for the limit of 5 minutes and for the timeout. It refuses a text that cannot end in 5 minutes before the first key. A text of 10,000 characters in mode `immediate` always fits (#32).
- The tunnel of a node uses the same path as its other requests to the relay when the path of the relay URL has an escaped slash (`%2F`) (#2).
- `knoll link ls` and `knoll link add`: names show as text (#57).
- CLI: Ctrl-C at a yes/no question counts as no at once. Before, the command waited for Enter.
- Updates: an update no longer cancels a running or waiting job without a word. **Update now**, a remote upgrade and `knoll update` refuse while a job runs that the restart cancels: a build, download or load of a den image, a den clone or a runtime job. The mode **Auto** installs at a later check or quit. The update waits at most 6 hours from the first refusal. After that, the next try runs, and the restart cancels the job. The upgrade dialog names the jobs before the click (#18).
- Updates: a second **Update now** does not start a second install while an update runs. To start an update again, select **Update now** or **Upgrade**: the update job has no **Retry** (#18).
- While Knoll installs an update and restarts, a request for a new job fails with the reason. Before, the restart canceled the job (#18).
- `knoll den import` on a node with team links no longer makes a local den without a warning. On a terminal it asks where to make the den before it sends the archive. With `--json`, with `-`, or when stdin or stderr is not a terminal, it does not ask: it warns on stderr. When no signed-in profile is in the linked team, it shows the commands to run. In the UI, the import form says when the den will be local (#3).
- Ctrl-C at the node question of `knoll den create` and `knoll den import` stops the command at once.
- `knoll den import` prints control characters, Unicode format characters and line separators in the names of files, dens, nodes and teams as escapes, for example `\x1b`: in its question, its warning, its errors, the import line and the result. It puts the names of linked teams in quotes, with the relay of the team. The node question of `knoll den create` shows the same escapes, and both questions cut a long name.
- A profile with the name `relay` works: the hub no longer answers 404 to each request for its relay.
- Releases: **Re-run failed jobs** after the publish (for example when GHCR failed) finishes GHCR and the Homebrew tap. The job takes `SHA256SUMS` and `SHA256SUMS.sig` from the published release and checks each file against them, instead of stopping because they were missing (#8).
- Releases: the check of the commit identities accepts the merges on GitHub of the maintainer and of Dependabot. Before, each of these commits stopped a release, because its committer is `noreply@github.com`.
- `restart` stops and starts a den in the state `error` whose container still runs, for example a den that was not ready in time. Before, the container did not stop, and the restart only waited again (#16).
- `start` does not delete a den with **Delete when stopped** in the state `error` whose container still runs. It waits for the den again (#16).
- UI: a den in the state `error` has **Start**, **Restart** and **Stop** on its page, and **Start** and **Stop** in the dens list. A temporary den has no **Start** there (#16).
- A client that cancels `restart` after the stop began ends only the wait: the den still starts and gets its secrets. A den that was in the state `error` shows `error` again while the node waits until it is ready (#16).
- `restart` gets the secrets of a den before it stops it. If they are not available, the restart fails and changes nothing. Before, the den stopped, and a temporary den was deleted (#16).
- When the node settings change or Knoll stops during a `restart`, Knoll first waits until the container of the den runs again and has its secrets. The system can end Knoll before that: then the den can stay stopped (#16).
- A `start` or `restart` that waits when the node settings change or Knoll stops ends with an error that says so. The den continues as it is (#16).
- `stop` directly after a canceled `start` or `restart` stops the den. Before, it could answer that the den is stopped while the den ran (#16).
- A restart does not delete a temporary den that is ready when Knoll cannot store its state. When the start in a restart takes too long, the deleted den keeps the true reason (#16).
- `start` of a den in the state `error` does not stop its running container when Knoll cannot write the secrets (#16).
- A stop waits at most 10 seconds in total for the deletes of secret files. Before, a den that did not answer could block its own stop (#16).
- UI: **Start**, **Restart**, **Stop** and **Delete** wait up to 7 minutes for the node. Before, the UI canceled the call earlier than the node, and a den that was not ready showed as running (#16).
- UI, MCP and docs: they say that a restart deletes a temporary den that does not start again (#16).
- UI: the page of another den starts new. Dialogs, opened tabs and terminals of the den before do not stay.
- UI: on the den page, an arrow key that selects the **Terminal** tab keeps the focus on the tab. A click on the tab puts the focus in the terminal, as before.
- UI: the tabs of the den, node, relay and team pages leave keys with Cmd, Ctrl, Alt or Shift to the browser, for example the shortcut for **Back**. **Home** and **End** select the first and the last tab on all four pages (#23).
- UI: the usage charts leave keys with Cmd, Ctrl, Alt or Shift to the browser, for example the shortcut for **Back**. Before, an arrow key with one of these keys moved the marker of the chart (#46).
- UI: the main navigation marks **Relays** as the current page on the page of one relay and on its tabs, also in the menu of a narrow window. Before, it marked **Relays** only on the list of relays (#47).
- UI: on the node, relay and team pages, the focus moves with the selected tab when you use the arrow keys, **Home**, **End**, **Back** or **Forward** in the tabs. On a narrow screen the tab strip scrolls to the selected tab. A click or Enter on the selected tab adds no history entry (#45).
- UI: the den page fits a phone screen from 320 px, on every tab. The den actions wrap, and each is at least 44 px high there. The menus and tooltips of the page open inside the screen. The display toolbar wraps when its parts do not fit on one line. At a window width of 1200 px or more, the actions are beside the title when the title line fits there, also for a den in the state `error` (#24).
- `knoll den forward` and `knoll den forward --into`: when the local hub restarts, the command makes its forwards again on the same local ports and prints one line for each. A short network cut does not end `--into`. When a forward cannot come back (the port is in use, the den is stopped or gone, the den port is disabled, no permission), or when the hub does not come back in 2 minutes, the command exits with an error. Before, it ran without a listener and printed nothing while the hub was away, and ended when the hub came back (#1).

### Security

- Knoll uses only dens whose id and name have the format that Knoll makes. The relay, the hub, the CLI and the MCP tools leave out others and report the node.
- The local hub shows a node of a relay as this machine only while a link of this machine with the same team id is connected, or for the relay in the same process. Update and restart `knoll serve` too, not only the CLI. When the profile and the link use two URLs of one relay, the relay must confirm the URL of the profile (a relay with this version, and its `--public-url` or a loopback URL). Else a linked den shows without its team: use the same URL in both.
- `knoll den forwards rm`, `start`, `stop` and `edit` with a short id that matches two forwards stop and list their refs, also when one of the ids is equal to it.
- Dependencies: Dependabot proposes a version update only when the version is at least 7 days old (security updates are not delayed), and `bun install` in `ui/` skips npm versions younger than 7 days. This gives time to find and pull a malicious release before it reaches Knoll.

## [0.3.1] - 2026-12-17

### Added

- Releases: the release job pushes the `v*` and `images-*` tags with a tag deploy key. `images-*` tags are signed annotated tags, like `v*` tags.
- Docs: "Den archives are trusted input". The export and import dialogs say that an archive is not signed and holds `/home/knoll` and the environment of the den.
- README: screenshots.

### Changed

- Releases and images build with the newest Go 1.27 patch release.
- The base images of the server, dind and den images are pinned by digest. The den images get a new version.
- Dependency updates for Go and the UI, and fixes for the dev-only advisories of `cross-spawn` and `semver`.
- The Homebrew formula passes `brew audit --strict`.

### Fixed

- Releases: the release job with the tap deploy key no longer tries to read or create a private tap repository with the job token. Before, the job stopped at the tap step after the release was published.
- A handler panic in the in-process hub gives an error, not a crash.
- UI: the "Group" label stays with its buttons.

### Security

- An imported den gets its ports disabled.
- Den archives are readable only by their owner.
- Clone and import keep only `user.*` extended attributes of the home.
- A den container no longer inherits the `knoll.*` labels of its image.

## [0.3.0] - 2026-12-16

First release of Knoll.
