# Knoll CLI

`knoll` is one binary. It is the command line tool, the MCP server for AI agents, and the full app (`knoll serve`). This page shows how to install it, sign in, and use teams, rules and MCP.

## Install

The desktop apps put `knoll` on your PATH (setting "Install CLI", on by default). On a machine without the app, use Homebrew (`brew install --formula mburakdonmez/knoll/knoll`, see [Getting started](getting-started.md#homebrew-macos-and-linux)) or an installer script.

macOS and Linux (installs to `~/.local/bin`, no sudo):

```sh
curl -fsSL https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh | sh
```

Give options after `sh -s --`, for example `curl -fsSL <url> | sh -s -- --bin-dir ~/bin`.

Windows PowerShell (installs to `%LOCALAPPDATA%\Knoll\bin` and adds it to your user PATH, no administrator rights):

```powershell
irm https://github.com/mburakdonmez/knoll/releases/latest/download/install.ps1 | iex
```

`irm | iex` takes no parameters: set `KNOLL_INSTALL_VERSION`, `KNOLL_INSTALL_BIN_DIR` or `KNOLL_INSTALL_NO_PATH=1` first, or use `& ([scriptblock]::Create((irm <url>))) -BinDir C:\tools`. From a file: `powershell -ExecutionPolicy Bypass -File install.ps1`. A failure shows an error and keeps the PowerShell window open.

Each release has both scripts as files, listed in its signed `SHA256SUMS`. To read a script before it runs, download it, read it, then run it: `curl -fsSLO <url>`, then `sh install.sh`.

Both scripts download the archive for your OS and CPU from the GitHub release, and compare its SHA-256 with the `SHA256SUMS` file of the release. A mismatch stops the install. They need no token. When every release is a pre-release, they ask the GitHub API for the newest one: GitHub allows 60 API requests an hour for each IP address. With `KNOLL_RELEASE_TOKEN` set to a GitHub token, the scripts read the release from the GitHub API with that token (more requests, or a private fork).

| install.sh | install.ps1 | Meaning |
|---|---|---|
| `--version 0.3.0` | `-Version 0.3.0` | Install this version. The default is the latest release. When there is only a pre-release, the default is the newest pre-release. |
| `--from-file PATH` | `-FromFile PATH` | Install from a local archive (`.tar.gz`, `.zip`) or a binary. The script uses `SHA256SUMS` next to the file when it is there. |
| `--checksums FILE` | `-Checksums FILE` | The `SHA256SUMS` file for `--from-file`. |
| `--system` | | Install to `/usr/local/bin` (with `sudo` when necessary), and set up the root helper. |
| `--bin-dir DIR` | `-BinDir DIR` | Install to another folder. |
| | `-NoPath` | Do not change the user PATH. |
| `--force` | `-Force` | Replace a `knoll` that the desktop app installed. |
| `--uninstall` | `-Uninstall` | Remove `knoll`. Your data in `~/.knoll` stays. |
| `--base URL` | `-Base URL` | Read the release files from `URL`, for example `https://relay.example.org/releases`. Same as `KNOLL_RELEASE_BASE`. |
| `--relay URL --pair CODE` | `-Relay URL -Pair CODE` | After the install, link this machine to the team of the pairing code (`knoll link add`). When the machine already has a link to the relay, the script keeps it. |
| `--service` | `-Service` | Run `knoll serve` at boot and login. Linux: a systemd user unit `knoll.service` with lingering, or a system unit as root. macOS: the launchd agent `com.mburakdonmez.knoll.serve`. Windows: the scheduled task `Knoll` at logon, without a window. A second run replaces it. |
| `--root-helper` | | Also set up the Knoll root helper: sudo asks for the password one time. By default, only `--system` sets it up. Without it, Knoll sets up the helper when a step needs root, or you run `knoll root-helper setup`. `--no-root-helper` turns it off, also with `--system`. |
| `--skip-install` | `-SkipInstall` | Download nothing. Use the `knoll` that is installed, for example from Homebrew. |
| `--dry-run` | `-DryRun` | Show each step, the unit or plist text and the commands. Change nothing. |

A relay serves both scripts at `<relay>/install.sh` and `<relay>/install.ps1`, and the release files of its version at `<relay>/releases`. **Add a node** on the relay page gives the full command. See [Add a node](relay.md#add-a-node).

To update, run `knoll update` (or `knoll update --check` to only look). It installs the newest signed release in place of the binary. It needs no token. When the update restarts the running Knoll (a `.deb` with `knoll.service`, or a system install with services), it refuses while a job runs or waits that the restart cancels, also with `--yes`. Wait until the job ends, or cancel it with `knoll job cancel`. The update waits at most 6 hours, from the first refusal. After that, the next try runs, and the restart cancels the job. No update waits for a job that runs, or waits in the queue, for more than 6 hours: `knoll update` names it before the question. A job that starts after the last check of `knoll update` is lost. Details, channels and the other ways Knoll updates: [Updates](updates.md).

| `knoll update` flag | Meaning |
|---|---|
| `--check` | Show the installed and the newest version. Change nothing. |
| `--yes`, `-y` | Do not ask before the update. |
| `--channel stable\|beta` | Use this channel once (default: the `update_channel` setting). |
| `--version 0.3.1` | Install this version, also an older one. |

Root access: an update of a `.deb` or of a `knoll` that only root may write, and the root steps of the built-in runtime on Linux, go through the Knoll root helper. The `.deb`, the desktop app, the Windows installer and `install.sh --system` (or `--root-helper`) set it up at the first install. Elsewhere, run `knoll root-helper setup` one time: sudo, polkit, the macOS administrator dialog or UAC asks for the password once. `knoll root-helper status` shows the state. See [Security](security.md#the-root-helper).

The scripts need no token. GitHub allows 60 API requests an hour for each IP address without a token. If you reach the limit, set `KNOLL_RELEASE_TOKEN` to a GitHub token (for example `$(gh auth token)`). With a token, the scripts need `curl` (macOS, Linux) to download a GitHub release. To install from a mirror, set `KNOLL_RELEASE_BASE` to its base URL. The scripts then read `<base>/download/v<version>/` and `<base>/latest/download/`, and send `KNOLL_RELEASE_TOKEN` to the mirror when it is set. You can also copy an archive to the machine and use `--from-file`.

## Where commands go

A command goes to the first target that applies:

1. `--url` and `--token` (or `KNOLL_TOKEN`), when you give them.
2. A running local `knoll serve`. It sees the local node and the nodes of all your profiles.
3. The relay of the selected profile, directly.

Global flags:

- `--profile NAME` (or `KNOLL_PROFILE`) selects a profile. The default is the current profile.
- `--team TEAM` selects a team by id or slug, and in some commands also by name. The default is the team of the profile. See [How Knoll finds a team](#how-knoll-finds-a-team).
- `--json` prints JSON. Every command has it.

With a local `knoll serve`, `--profile` and `--team` select which nodes `knoll node` and `knoll den` see. A node of a profile has a ref like `work:t1a2:n3b4`. Use the ref with `--node` when two nodes have the same name: see [How Knoll finds a den or a node](#how-knoll-finds-a-den-or-a-node).

### How Knoll finds a team

What `--team` takes depends on the command:

| Command | `--team` takes | It looks at |
|---|---|---|
| Commands for nodes and dens, and the MCP tools for them, when `knoll serve` runs or with `--url` to it | The id, the slug or the name | The teams of all profiles, or of `--profile`, and the teams that this node is linked to |
| `knoll link add` | The id, the slug or the name | The teams of the profile |
| Commands that go directly to a relay, for example `knoll team`, `member`, `group`, `rule`, `secret`, `invite`, `pair`, `admin`, the MCP tools for secrets, and all other commands when no `knoll serve` runs | The id or the slug | The teams of the profile. The relay finds the team |

For the first two rows, these rules apply:

- A value of 16 characters, `0` to `9` and `a` to `f`, is an id. It never selects a team by its slug or name. If no profile and no link has a team with this id, the command stops and names the profiles that did not answer.
- If Knoll finds more than one team id for a slug or a name, the command stops and lists each team with its id, slug, relay and profile. Uppercase and lowercase letters are the same. Use the id, with `--profile` when you have profiles on several relays. With `--url`, a profile has no effect: then use a node ref in `--node`, and no `--team`. A team counts also when its nodes are offline.
- A value that no team has is an error.
- A team is one team of one relay URL. If the command stops because several relay URLs have a team with the id, add `--profile`. With `--url`, a profile has no effect: use a node ref in `--node`, and no `--team`.
- One relay can have two URLs, for example a name and an IP address. Knoll counts them as one relay only when it can prove this with a connected link of this node. So use one URL in your profiles and in the link. If a team id stops because of two URLs of one relay, add `--profile`. See [Which node a command uses](security.md#which-node-a-command-uses).
- A link has no slug. When no profile gives the team, and this node only has a link to it, use its id, or its name from the time of the link.

A slug or name of a team outside the current profile is not clear in two cases:

- A profile gives no teams, because its relay does not answer in 10 seconds, refuses the list or ended the session.
- This node has a link to another team, and no profile is in that team. The slug of that team is not known.

The command then stops, and lists what is not known. It also shows what selects the team that it found. Use all that it shows:

- `--team` with the id.
- `--team` with the id, and `--profile`, for example when you have profiles on several relays.
- With `--url`, where a profile has no effect: the id, or a node ref in `--node` and no `--team`. If no profile is in the team, sign in first. Then `knoll node ls` shows the ref.

When Knoll knows no profile for the team, it says so in words. When it knows no profile that is in the team, the message can have a profile whose relay did not answer. Knoll does not know if that profile is in the team.

In scripts, do not use a slug or a name. Use the id, with `--profile` when you have profiles on several relays. With `--url`, use a node ref in `--node`, and no `--team`. When a relay does not answer, a command can wait up to 10 seconds for it each time that it reads a list, as it does without `--team`.

With `--team`, a second account at the relay URL of the team counts as missing when it did not answer. Then the rules for a name in [How Knoll finds a den or a node](#how-knoll-finds-a-den-or-a-node) apply. Use one relay URL in all your profiles of a relay.

### Questions

Some commands ask a question on a terminal, or ask for a password or a secret value.

| What you do at the question | What the command does | Exit code |
|---|---|---|
| Ctrl-C | It ends at once. | 130 |
| SIGTERM from another process | It ends at once. | 143 |
| An answer that is not `y` or `yes`, or only Enter, at a `[y/N]` question | It ends. | 1. At the question that cancels the install or start of a runtime: 0 |

At a hidden question on Windows, Ctrl+Backspace deletes the word before the cursor, up to a blank.

This is true for a command in the foreground. A command that is stopped (Ctrl-Z) or that runs in the background can miss SIGTERM at its question. To end it, bring it back with `fg`, or use `kill -9`. After `fg`, a hidden question hides your input, and waits for it as before.

After Ctrl-C and SIGTERM, the command changes nothing more, and the terminal shows again what you type. Text that you typed without Enter is deleted, so it does not go to your shell. Changes from before the question stay. For example, `knoll den clone --prepare` can get an image before it asks if the den can stop.

The same exit codes apply when sudo asks for the password in `knoll root-helper setup` or `knoll update`, and until sudo ends. There is one exception: Knoll cannot end a sudo that runs as root. If sudo still runs 1 second after the signal, Knoll says so and waits until sudo ends. Until then, sudo can still take the password and set up the root helper. The exit code stays 130 or 143, and `knoll update` does not install the update.

After the signal, Knoll says what sudo did:

- sudo was successful: the root helper is set up.
- sudo ended with an error: parts of the root helper can be there, for example its config or its service. Knoll does not know if the root step started. `knoll root-helper status` shows if the helper answers. To complete the setup, run `knoll root-helper setup` again. To remove the root helper, run `sudo knoll root-helper uninstall`.

Ctrl-C while a runtime installs or starts asks if you want to cancel. At that question, a second Ctrl-C ends the command with exit code 130, and the answer no ends it with exit code 0. In both cases, the install or start goes on in the background. After the answer yes, one more Ctrl-C ends the command with exit code 130, and the cancel can go on in the background. See [Runtimes](runtimes.md).

SIGTERM ends a command that waits for a runtime or for jobs with exit code 143. The install, the start or the jobs go on in the background.

### Input from a terminal or a pipe

Some commands read standard input to its end, for example `knoll den input <den> type --file -`, `knoll den exec -i`, `knoll den cp -`, `knoll fs cp -`, `knoll den import -` and `knoll secret set`. At a terminal, Ctrl-D ends the input (Windows: Ctrl-Z, then Enter).

Ctrl-C ends such a command with exit code 130 while it reads, and SIGTERM ends it with exit code 143. The command does not send the input, or its upload breaks off. So nothing changes in the den or on the node: no new file, no part of a file, no change of an old file and no new den. This is also true in a pipeline, for example `tar cz src | knoll den cp - dev:src.tgz`.

There is one exception: with a link as the destination, the upload writes directly into the file behind it, so an upload that breaks off can leave a part there.

A signal that comes after the end of the input is too late to stop the change. `cp -` and `import -` then say that they sent all of the input and that the file or the den can be there, with exit code 130 or 143. The other commands end with exit code 1 then. For a pipe, the command waits 50 ms for a signal after the end of the input. At a console of Windows, it waits 1 second.

## Sign in

Knoll has no built-in relay. Give the relay URL the first time:

```sh
knoll login --relay https://relay.example.com
```

On a terminal, this starts a browser confirmation. The command shows a link and a code. Open the link in a browser where you are signed in, make sure that the page shows the same code, and approve. Add `--open` to open the link in your default browser.

Other login forms:

| Form | Command |
|---|---|
| Email and password | `knoll login --relay URL --password --email you@example.com` |
| New account | `knoll login --relay URL --signup --email you@example.com` |
| One-time login token | `knoll login --relay URL --token wl_...` |
| API token | `knoll login --relay URL --api-token wt_...` |

The password comes from `KNOLL_PASSWORD`, else from a hidden prompt, else from one line of standard input.

To sign in on a second machine without a password:

1. On a machine where you are signed in, run `knoll login-token create`.
2. On the second machine, run the `knoll login --relay ... --token wl_...` command that it prints. The token works one time, for 10 minutes.

For CI and agents, create an API token with `knoll token create ci`. The token works in the selected team only, unless you add `--any-team`. The relay shows the token one time.

A relay URL must use `https`, except on the loopback address. To allow `http` on another address, add `--insecure-relay` or set `KNOLL_INSECURE_RELAY=1`.

## Profiles

Each login saves a profile: one relay, one account and its session. The profiles are in `~/.knoll/profiles.json` (mode 0600). The default name is `<email>@<relay host>`. Use `--name` to choose a name.

```sh
knoll profile ls              # * marks the current profile
knoll profile use work        # make "work" the current profile
knoll profile show            # the user and the teams of the current profile
knoll profile rename work job
knoll --profile job team ls   # one command with another profile
knoll logout                  # sign out of the current profile and remove it
knoll logout --all
knoll profile rm work home    # sign out of these profiles and remove them
```

CAUTION: When `knoll serve` runs, `logout` and `profile rm` also remove the node links that the profile created. They delete all dens of these links, with all files in them. You cannot undo this. Ctrl-C stops the command, but not a removal that `knoll serve` already does.

- Before they delete dens, the commands show each link that has dens and the number of dens, and ask one time for all profiles. The question also says that all links of the profiles go. If you do not answer yes, nothing changes.
- The commands count again before they remove each profile. If a profile has a new link or a new den, they keep this profile, report an error and go on with the next profile. Then run the command again. `knoll serve` compares the dens with this count, so a den that comes after the count also stops the removal.
- When Knoll cannot count the dens, for example because the runner is off, the commands say so and also ask.
- `--yes` (`-y`) skips the question and the second count. Without a terminal, a sign-out that can delete dens needs `--yes`.
- A sign-out that deletes no den does not ask.
- When dens of a removed link are still there after the sign-out, the commands say so, as `knoll link rm` does.
- When no `knoll serve` runs, the links and their dens stay, also after the next start. The commands show these links. `knoll link rm <link id>` removes a link and its dens.
- A link that you moved to a new relay URL with `knoll link set-url` does not belong to a profile with another URL. It stays.

The commands never print a session token. A login on one relay gives no access to other relays.

## Teams

```sh
knoll team ls                       # * marks the selected team
knoll team create "Build farm" --slug build --use
knoll team use build                # the default team of this profile
knoll team show
knoll member ls
knoll member role ann@example.com manager
knoll invite create --email bob@example.com --role member
knoll invite ls
knoll billing show                  # relay with plans on only: plan, limits, seats
knoll billing checkout --seats 2    # plans on, owner only: prints the Stripe link
```

Roles:

- **owner**: everything, also billing, team deletion and owner changes.
- **manager**: everything except billing, team deletion and owner changes.
- **member**: the team defaults and the rules.
- **viewer**: view only, unless a rule allows more.

On a relay with plans off (the default), `knoll team ls`, `knoll team show` and `knoll billing show` print no plan, seat or limit. With plans on, a plan limit stops a command with the error code `quota_exceeded`. When your role or a rule stops it, the code is `forbidden`.

## Prepare a node

A node needs a runtime and the den images (`desktop`, `shell`) before it can create dens. Knoll does not download or build them unless you ask. One command queues the jobs for both and follows them:

```sh
knoll node prepare                                  # the default runtime and both images
knoll node prepare --runtime builtin --default --cpus 4 --memory 8g   # set up builtin and make it the default
knoll node prepare --runtime docker --images shell
knoll node prepare --source build --no-wait         # queue the jobs, print their ids and return
knoll node ls                                       # RUNTIME is the default runtime, READY is "yes" or "not prepared"
```

| `knoll node prepare` flag | Meaning |
|---|---|
| `--runtime docker\|builtin` | The runtime to set up. The default is the current default runtime. |
| `--default` | Make the runtime the default. A node without a default runtime always gets one. |
| `--images desktop,shell` | The images to get. `--images ""` sets up the runtime only. |
| `--source release\|build` | `release` downloads the signed images of this Knoll release. `build` builds them on the node. The default is the `image_source` setting (`release`). |
| `--yes`, `-y` | Do not ask before a download. On a terminal, the command shows the download sizes and asks first. |
| `--no-wait` | Queue the jobs, print their ids and return. |
| `--cpus`, `--memory`, `--disk` | builtin on macOS: the size of the VM. |

When the release has no images for the node (offline, no token, a development build), the command prints why and suggests `--source build`. It exits with code 1 and never builds on its own.

The command shows one line per job, redrawn on a terminal. Ctrl-C stops the display only: the jobs go on, and the command prints `knoll job cancel <id>` for each one. The exit code is 1 when a job failed, and 2 when a job was canceled.

A node can run docker and builtin at the same time. `knoll runtime default <docker|builtin>` changes the default. Details: [Runtimes](runtimes.md).

### Images

```sh
knoll image ls                          # status, size, sources and the dens that use each image
knoll image prepare                     # desktop and shell on the default runtime
knoll image prepare desktop --runtime builtin --source build
knoll image rm shell -y                 # free disk; an image in use stays
```

`knoll image prepare` has the same `--source`, `--yes` and `--no-wait` flags as `knoll node prepare`. An image of an older Knoll version shows as `outdated (update available)`. Dens start from it until you run `knoll image prepare`.

### Jobs

Each runtime install or start, image download, load and build, and app update download is a job of the node.

```sh
knoll job ls                            # ID, STATE, TITLE, PROGRESS, AGE
knoll job ls --node build-box --json
knoll job cancel job_7d2c41a9e0b3       # nothing the job made stays
knoll job retry job_7d2c41a9e0b3        # queue a failed or canceled job again
```

PROGRESS shows the percent, `Step N/M` of a build, MB done of total with the speed, and the time left. `cancel` and `retry` need the `manage` permission on the node.

### Settings

```sh
knoll settings                                  # the settings of this machine
knoll settings set image_source build           # release (default) or build
knoll settings set image_update_mode auto       # auto, ask (default) or off
knoll settings set start_at_login on            # the desktop app starts at login (default off)
```

`knoll settings set` changes `node_name`, `image_source`, `image_update_mode`, `update_mode`, `update_channel`, `agents_auto_update`, `engine_auto_update` and `start_at_login`. With a running `knoll serve`, the change applies at once. Else the command writes `config.json`, with the same checks.

`engine_auto_update` (`on` or `off`, default `on`) updates gVisor of the built-in runtime one time after a Knoll update, when the runtime is idle. See [Runtimes](runtimes.md#versions-and-gvisor-updates).

`start_at_login` (`on` or `off`) makes the desktop app start in the background when you log in. Only the desktop app applies it: `knoll serve` alone stores the value and does nothing with it. See [Desktop app](desktop-app.md#start-at-login).

### Dens

```sh
knoll den ls                                          # the dens of every node, local and every team
knoll den ls --node build-box                         # one node
knoll den create --kind desktop --node build-box      # on the default runtime of build-box
knoll den create --kind shell --runtime builtin --isolation runsc
knoll den create --kind shell --team acme             # in a team
knoll den create --kind shell --local                 # on this machine, in no team
knoll den create --kind desktop --prepare --source release   # prepare a missing image first
```

`ls` shows NAME, NODE, TEAM (`local` for a den made on this machine), STATE, KIND, RUNTIME and AGE. A node that does not answer prints one line on stderr, and the others still list. A den argument is an id or a name: see [How Knoll finds a den or a node](#how-knoll-finds-a-den-or-a-node).

`create` needs `--node` when more than one node lets you create dens. On a terminal it asks for the node. It also needs `--node` when the only node that can create is not this machine and a relay did not answer, or another node on which you can create dens is offline. `import` has the same rule. When this node is in a team and you do not say where the den goes, `create` asks, or it writes a warning before it makes a local den: see [Import into a team or as a local den](#import-into-a-team-or-as-a-local-den). `--runtime` picks the runtime (`docker`, `builtin`). A den stays on the runtime it was created on: to use another runtime, [clone it](#clone-a-den). `--isolation` picks the OCI runtime (`auto`, `runc`, `runsc`). When the image of the kind is not ready, `create` stops, creates nothing and prints both options with their size and time:

```text
  Download (870 MB):       knoll image prepare desktop --node work:t1a2:n3b4 --source release
  Build locally (~4 min):  knoll image prepare desktop --node work:t1a2:n3b4 --source build
```

Or add `--prepare --source release` (or `build`) to the create command. Preparing needs `manage` on the node. Without it, ask a team manager.

#### How Knoll finds a den or a node

A den argument is a den id (12 characters, `0` to `9` and `a` to `f`) or a den name.

1. Each node looks for a den with that id, then for a den with that name.
2. If one node has a match, the command uses that den.
3. If two or more nodes have a match, the command stops and lists each den with its id and its node ref. Add `--node <ref>`. The message says when the den id is sufficient too.

The value of `--node`, and of each other node argument, is a node ref, a node id or a node name. A ref names one node. If an id or a name matches two nodes, the command stops and lists what selects each node. An empty node argument is an error, for example `knoll node rm ""`. An empty value of the flag (`--node ""`) is the same as no `--node`. So in a script, make sure that a variable in `--node "$NODE"` is not empty.

On a direct connection to a relay, the ref is the node id. There, an id that Knoll did not generate (16 characters, `0` to `9` and `a` to `f`) does not win over the same name of another node. Then use the name of the node. If another node has that name too, use a local `knoll serve`, whose refs always name one node, or give the other node a new name.

When a node is offline or slow, or a relay did not answer, a den with the same name can be there. Then a name without `--node` is not always sufficient:

| Command | When a node or a relay did not answer |
|---|---|
| Deletes something: `den rm`, `den stop` and `den restart` of a `--rm` den (a restart that fails deletes it), `den set --rm`, `fs rm`, `fs mv`, `den activity delete`, `den record rm`, `den ports rm`, and `den clone` or `den export` when they stop the den. For a node: `node rm`, `runtime remove` | The command stops and changes nothing |
| Sends data, opens the network or changes access: `den cp` into a den, `den exec`, `den shell`, `den input` with text or keys, `den secret`, a change of `den secrets`, `den forward`, `den expose`, `den ports enable`, `den ports url`, a change of `den tag`, `den clone`, `den export`. For a node: a change of `node tag`, `rule add`, and `--node` of `den create` and `den import` | The command stops. For a den or a node on this machine, it prints a warning and continues |
| All other commands | The command prints a warning on stderr and continues |

The message starts with what to give: the den id when it selects only one den, and the node ref. Then it names the den and the node, and what did not answer, with the reason: offline, no answer, no answer in time, or an error. `knoll den ls` shows the text of the error. Make sure that the node in the message is the node that you want, before you use the id or the ref. These commands run with no warning:

```sh
knoll den rm 4f1c2a9b7d3e --node work:t1a2:n3b4
knoll den rm dev --node work:t1a2:n3b4
```

A node name follows the same table when a relay did not answer. An offline node stays in the node list, so its name is not a problem.

A command that needs a node, but has no `--node`, uses the node of this machine. If this machine has no node, it uses the only node in the list. When a relay did not answer, that relay can have more nodes, so the command follows the same table: `runtime remove` stops, and `runtime ls` prints a warning.

In a command that Knoll proposes, each name, id and ref of others has only characters that are safe to copy into a shell: letters, digits and `.`, `_`, `:`, `@`, `%`, `+`, `-`. In place of another value, the message gives the id, a placeholder such as `<ref>`, or the advice to give the profile or the node a new name. This is not so for URLs, for file paths, and for values that you typed in the same command. A node or a relay can also send a complete command, for example to update that machine. Knoll shows such a command as text, so read it before you run it.

In a script, use `--node <ref>` together with the den id. Take the full ref from `knoll node ls`.

After an update of the CLI, update the relay and the local `knoll serve` too, and restart `knoll serve`. See [Use Knoll safely](security.md#use-knoll-safely).

A node can send a den with an id or a name that is not valid. Knoll does not use such a den. `den ls` prints one line about it on stderr.

#### Text from other machines

Names, tags, errors and other text that a node, a relay or a team member chose can have control characters. The CLI prints a control character, a Unicode format character or a line separator as an escape, for example `\x1b`. This is not so for JSON, and not for the output of `den exec`, `den shell`, `den logs` and `den cp <den>:<path> -`.

#### Start, stop, restart and remove

```sh
knoll den stop dev desk              # stop two dens; the files stay
knoll den start dev desk
knoll den restart dev desk
knoll den rm dev desk                # asks once on a terminal, then removes both
knoll den rm dev desk --yes          # does not ask
knoll den rm --forget dev desk       # their engine is gone: removes them from Knoll only
```

`start`, `stop`, `restart` and `rm` take one or more dens, each by name or id:

- Knoll finds every den before it asks a question or changes a den. Then it handles the dens one at a time, in the order of the arguments.
- Each den gets one line, for example `Stopped dev (4f1c2a9b7d3e): stopped`. When you give the same den two times, also by name and by id, Knoll handles it once.
- A failure does not stop the command. It prints `<name>: <error>` on stderr, goes on with the next den, and ends with `could not stop <names>` and a non-zero exit code. With one name, `start`, `stop` and `restart` print only the error.

`rm` asks once on a terminal and names every den that it removes. `--yes` (`-y`) skips the question. Without a terminal, `rm` removes the dens without a question, also without `--yes`, so that scripts from before this option keep working.

When the container of a den is in another engine than the one that Knoll uses now, `rm` refuses and deletes nothing. `knoll runtime ls` shows the last endpoint of that engine, and the command that selects it. If that engine was reset or removed, use `--forget`. It removes only the entry of the den in Knoll and deletes no files. Secret values stay in the den. If its engine is used again, the den comes back as a den of this computer only, not in the team. It refuses a den that Knoll can delete, and it needs Knoll 0.3.2 or newer on the node. See [Dens in another engine](runtimes.md#dens-in-another-engine).

When the runtime of a den does not answer, `rm` also refuses and deletes nothing. Try again when the runtime answers, or use `--forget`. See [A runtime that does not answer](runtimes.md#a-runtime-that-does-not-answer).

A script that a person starts in a terminal has that terminal as its input. Thus `rm` asks there too, and the script waits for the answer. The question goes to stderr, so a script that hides stderr waits with no text. Add `--yes` to `rm` in such a script.

`stop` and `rm` do not wait for a `start` or a `restart` of the same den that runs, for example in another terminal or in the app. They end it. The `start` or `restart` then fails with `The start of den dev ended, because a stop came`. The start and the stop of the container itself always run to their end. If the runtime does not end this step in 17 seconds, `stop` or `rm` fails, says which step it waited for, and does not change the den. A node with Knoll 0.3.2 or older does not end the `start` or `restart`: there, `stop` and `rm` wait for it.

`stop` asks only when it deletes a den: see [Temporary dens](#temporary-dens). If the answer is not `y` or `yes`, the command changes no den and the exit code is not zero.

With `--json`, the number of names in the command picks the output:

| Command | One name | Two or more names |
|---|---|---|
| `start`, `stop`, `restart` | The den object. No output on a failure. | One array of the den objects that succeeded, in the order of the arguments. `[]` when none did. |
| `rm` | No output | No output |

Failures are on stderr and in the exit code, not in the JSON.

The questions and the output lines of these commands cut a name or an id after 64 characters and show `…` there. The JSON has the name as it is.

#### A den in the state error

A den gets the state `error` when it is not ready in time: 3 minutes for a desktop den, 1 minute for a shell den. Its programs can still run.

- `knoll den restart dev` stops the den and starts it again.
- `knoll den start dev` waits for the den again. Programs that run continue.
- `knoll den stop dev` stops the den. It deletes a [temporary den](#temporary-dens).

A node with Knoll 0.3.1 or older has two differences:

- `restart` does not stop such a den. For a den that is not temporary, use `stop`, then `start`.
- `start` deletes a temporary den in this state, with its files.

#### Temporary dens

```sh
knoll den create --kind shell --name job --rm    # deleted when it stops
knoll den restart job                            # stop and start; the den stays if it starts again
knoll den stop job --yes                         # stops and deletes it
knoll den set job --rm=false                     # keep it when it stops
knoll den set job --rm                           # delete it when it stops again (it must run)
```

`--rm` works like `docker run --rm`. The den exists only while it runs. The node deletes it with its container, its home volume, its ports and its entrances when it stops:

- `knoll den stop`, **Stop** in the app or the notch, `stop_den` of MCP, or `POST .../stop` of the API.
- The main program of the den ends or crashes, for example `sudo kill 1` in the den. The node sees it within about 2 seconds.
- The runtime or the computer stops the den. The runtime does not start such a den again. The node deletes it when it sees the runtime again.
- The creation fails, or the start of a restart fails. `GET` of the den then answers 404 with the reason, for 15 minutes, so `create` and the app show why.

`restart` stops and starts the den as one action: the den stays. If the runtime refuses the start, or if the den does not become ready, the node deletes it. If the node does not get an answer, for example because the runtime hangs or Knoll stops during the restart, the den stays with its files. Then use `start`, `set --rm=false` or `rm`. If the den runs and its secrets are not available, the restart fails before the stop and changes nothing. On a terminal `stop` asks first. Without a terminal it needs `--yes`. With several dens, `stop` asks once, before it stops the first den, and names every den that it deletes. Without a yes it stops no den, also not the dens without `--rm`. Without `--yes`, `stop` reads a den that no question named again, directly before it stops the den. After a question it does this for each such den, and without a question for each den after the first one. If a stop now deletes the den, the command does not stop it and reports a failure. The list and the den page show the badge **Temporary**.

`set --rm=false` (**Keep this den** in the app) keeps the den when it stops. It needs `manage` on the den. It works as long as the container of the den exists, also in the state `error` and while the den starts or restarts. Then the den stays, also when the start fails. It does not work while Knoll creates the den, and not when the runtime of the den does not answer. A node with Knoll 0.3.2 or older needs a running den for this. `set --rm` turns the setting on again. It needs `manage` and `delete`, and a running den: a stopped den would be deleted at once. Recordings that ran end, and their files stay, as on a remove. The activity log stays 7 days, as on a remove.

### Clone a den

```sh
knoll den clone dev                                   # dev-copy on the same node and runtime
knoll den clone dev --name dev-2 --runtime builtin --isolation runsc
knoll den clone dev --to linux-box --root-fs drop --prepare
knoll den clone dev --live --dry-run                  # show the plan, change nothing
```

A clone is a new den with a new id. It gets the files inside and outside `/home/knoll`, the kind, the image, the resources, the display, the environment, the port settings and the tags. It gets no forwards, entrances, routes or secrets, and a new VNC password. The source keeps its id, name, files and everything that points to it. To remove the source after the clone, run `knoll den rm` yourself.

- `--to` picks the node of the clone (default: the node of the den). `--node` still selects the den. The target node must be in the team of the den. A den made on this machine without a team clones only on this machine.
- `--runtime` and `--isolation` pick the runtime and the OCI runtime of the clone. Default: the runtime of the den on its node, else the default runtime of the target node, and the isolation of the den when that runtime has it. On another node, the clone gets the default isolation of the target node, or `runsc` when the den uses `runsc`: the target node does not take `runc` from another node without `--isolation runc`.
- `--name` sets the name. Default: `<name>-copy`, then `<name>-copy-2`, `-3` and so on.
- `--cpus` and `--memory` change the limits of the clone. Default: the limits of the den.
- `--root-fs drop` copies only `/home/knoll` and starts from the base image. Use it when the target runs another CPU architecture (for example arm64 to amd64): the files outside `/home/knoll` cannot run there. `--prepare` gets a missing base image first, as `create` does.
- A running source stops for a short time while Knoll copies it, then starts again. The command asks first: add `--yes` to skip the question. `--live` copies it while it runs, but files in `/home/knoll` can change during the copy, for example a browser profile or a database file.
- A source with **Delete when stopped** (`create --rm`) never stops for a copy: a stop would delete it. Knoll copies it while it runs, as with `--live`, and asks nothing. When such a source has secret files, the clone is blocked: run `knoll den set <den> --rm=false` first. While the copy runs, `stop`, `restart` and `set --rm` of the source answer 409.
- The clone does not get **Delete when stopped** from the source. `--rm` gives it to the clone.
- `--dry-run` prints the plan: the size of the copy, how long the source stops, the steps, and what blocks the clone with the next step. It exits with code 1 when something blocks the clone.

The command follows the clone job, as `knoll job ls` shows it. Ctrl-C stops the follow, not the job. `--no-wait` returns at once. To stop the clone, cancel its job: `knoll job cancel <id> --node <source node>`. For a clone to another node, the target node has a job too (after 0.3.2). A cancel of one of the two jobs ends the clone. After a cancel on the target node, the job on the source node ends in about 30 seconds. When the runtime of the source den hangs, it ends after 11 minutes without data. After a cancel on the source node, the job on the target node ends when the partial clone is gone. A clone that fails or is canceled leaves nothing on the target, and the source runs as before.

### Export and import a den

```sh
knoll den export dev                                  # writes dev.den.tar.zst in this folder
knoll den export dev --live -o /backups/dev.den.tar.zst
knoll den import dev.den.tar.zst                      # on the default node and runtime
knoll den import dev.den.tar.zst --node linux-box --name dev-2 --runtime builtin
knoll den import dev.den.tar.zst --team acme          # in a team
knoll den import dev.den.tar.zst --local              # on this machine, in no team
knoll den export dev --live -o - | ssh other-host knoll den import -
```

`export` writes one den to one archive file. `import` makes a new den from that file on any node, also a node of another team or a machine without a relay. The archive holds:

- the files outside `/home/knoll` (the root file system of the den, as one image),
- the files of `/home/knoll` with their owners, modes and links,
- the settings: kind, resources, display, environment, the labels you set, and the port settings.

It holds no attached team secrets, forwards, entrances or routes. Attach the secrets and make the entrances again on the new den. The ports of the import are off: turn them on with `knoll den ports enable`, which needs **forward** through a relay. The environment variables and the files of `/home/knoll` are in the archive, so it can hold keys and tokens: see [Den archives are trusted input](#den-archives-are-trusted-input).

- A running den stops for a short time while Knoll copies it, then starts again, as for a clone. `export` asks first: add `--yes` to skip the question. `--live` copies it while it runs, with the same risk as `clone --live`. A den with **Delete when stopped** is always copied while it runs.
- The node copies the den into its Knoll folder first, then sends the archive. It needs free disk for the size of the image and of `/home/knoll`. `-o -` writes the archive to stdout.
- `import` checks the SHA-256 of each part before it uses the part, and refuses an archive of an unknown format version. A refused or canceled import leaves nothing.
- The new den keeps the name of the archive. When a den has that name, it gets `<name>-copy`. `--name` sets the name.
- `--runtime` picks the runtime (default: the default runtime of the node). The isolation is the default of that runtime, or `runsc` when the archive has `runsc`. `runc` never comes from an archive.
- The files outside `/home/knoll` are built for one CPU architecture. An archive of an arm64 den does not import on an x86_64 runtime.

#### Import into a team or as a local den

A local den is in no team, and [team secrets](secrets.md) cannot attach to it. These rules are for `knoll den import` and for `knoll den create`. When the node has links to teams (`knoll link ls`) and you give no `--local`, `--node`, `--team` or `--profile` (or `KNOLL_PROFILE`), the command makes sure that you know where the den goes:

- On a terminal, it asks before it makes the den or sends the archive. The list has the nodes that can create a den for you, this machine as a local den, and each linked team that you cannot use now, with the reason.
- Without a terminal, with `--json` and with `-` as the file, it does not ask. It writes a warning to stderr before it makes a local den. The warning lists each linked team with [what selects it](#how-knoll-finds-a-team). It lists at most five teams, and `knoll link ls --json` has the rest. It does not wait for a relay. The den, stdout and the exit code are the same as without the warning. To ask, the command needs a terminal for stdin and for stderr, because the question goes to stderr.
- When several nodes can create and you gave no `--node`, there is a question for the node. `import` needs both terminals for it too. `create` needs only stdin as a terminal, as in earlier versions. Thus, when only stderr is a file, `create` writes this question to the file and waits for the answer. To prevent this, add `--node`, `--local` or `--json`. The question marks this machine.

| Flag | Where the den goes |
|---|---|
| `--local` | This machine, in no team. No question and no warning. Do not use it with `--team`, `--profile` or `--node`. `KNOLL_PROFILE` has no effect. |
| `--team TEAM` | A node of the team. When several nodes of the team can create, the command asks. When it does not ask (no terminal, `--json` or `-`), this machine gets the den if it has a connected link to the team and can create there. One link that works is sufficient. If the link and the profile use two URLs, Knoll must also have the [proof](#how-knoll-finds-a-team) that they are one relay. In all other cases, the command stops: choose with `--node`. It also stops when only one other node of the team can create, and a node of the team on which you can create dens is offline. |
| `--node NODE` | That node. |

`--team` finds the team as [other commands for dens do](#how-knoll-finds-a-team). When `knoll serve` runs, there is no default team. When a team is not clear, `import` also shows the command that selects the team that it found. The command has `--profile` when you have a profile on another relay, or when you gave a profile. When Knoll knows no profile for the team, it says what to add. With `--url` and a profile on another relay, it asks for a node ref in `--node`. A team that is not usable now is an error: `import` never goes on to another team. If Knoll cannot read the links of this node, `--team` is an error too, because the value can mean the team of a link. On stderr, `import` and `create` name the node, the team and the relay of the den (not with `--json`). An error of `--team` has its code, for example `(not_found)`, after the problem.

Directly on a relay (no `knoll serve`, or `--url` with a relay), `--team` takes the id or the slug, not the name. The default is the team of the profile.

With `--url`, a profile has no effect: the hub at the URL uses the profiles of its own home.

An import into a team goes through the relay, so it needs a signed-in profile that is in the team and has **create** on the node. If not, `import` makes no den and says what to do:

- No profile is in the linked team: it prints the sign-in and the same import with `--team`. If you have a profile on another relay, it prints only the sign-in, and says which profile to add to the import. If this node is also offline in that team, it says so: look at `knoll link ls`.
- A saved profile is on the relay of the team, and the relay did not answer or the session ended: it is not known if the profile is in the team. Look at `knoll link ls` or `knoll profile ls --check`. Sign in again only if the session ended. `import` prints the sign-in and the same import.
- A saved profile is on the relay of the team, and the relay refused the list of teams: `import` prints the error of the relay, for example that you must confirm your email address.
- Only profiles on other relays gave no teams: `import` prints the sign-in to the relay of the team, and says which profiles it does not know about.
- The running `knoll serve` does not use the profile, because the relay has an `http://` URL that is not loopback: a new sign-in does not help. Start `knoll serve` with `--insecure-relay` or `KNOLL_INSECURE_RELAY=1`, only on a network that you trust. Then run the command again.
- The profile may not create: ask a team manager for the permission.
- The relay did not list this node in the team: try again. If the relay still does not list it, look at `knoll link ls` or ask a team manager.

`create` does the same as `import` in each of these cases. The command that it prints has the flags that you gave. If you gave `--env`, it prints only the flags to add, because an environment variable can hold a secret.

The own node of a relay host is in a team of its own relay, but `knoll link ls` does not list it. `create` and `import` know this team, and the same rules apply. To check its relay, use only `knoll profile ls --check`. A profile at another URL of this relay can show the node without a proof that it is this machine. Then the text says so, and names the node ref for `--node`. The running `knoll serve` must be newer than v0.3.2. With an older one, there is no question and no warning: use `--team`.

#### Den archives are trusted input

A den archive is not signed. The SHA-256 values show only that each part matches the manifest of the same file, not who made the file. An archive can hold any files and any settings, and the new den runs its programs. Import only archives from people that you trust. An archive also holds all of `/home/knoll` and the environment variables of the den, for example SSH keys, browser profiles and tokens. Keep your archives private.

Import refuses:

- an archive of an unknown format version, or a part whose SHA-256 is not the value in the manifest,
- entries outside the image or outside `/home/knoll`, entries under a symbolic link, hard links that point out, and devices, FIFOs and other special files,
- an `image_ref` that is not `knoll-clone/<id>:<tag>`, or that exists on the runtime already.

Import also removes the setuid and setgid bits of the files in `/home/knoll` and their `security.*` extended attributes.

Through a relay, `export` needs **manage** on the den, and `import` needs **create** on the node and counts against the den limit of the team. Both need Knoll v0.3.0 on the node.

The archive format (version 1) is a zstd stream of one tar with three entries, in this order: `manifest.json`, `rootfs.tar` (a `docker save` archive of one image, tagged only with the `image_ref` of the manifest, `knoll-clone/<12 hex>:<tag>`) and `home.tar` (a tar whose entries are `knoll` and `knoll/...`). `manifest.json` has `format` (`knoll-den`), `version`, `exported_at`, `exported_by`, `image_ref`, `den` (`name`, `kind`, `image`, `engine`, `isolation`, `arch`, `resources`, `display`, `env`, `labels`, `managed`, `created_at`, `ports`) and `parts` (`name`, `bytes`, `sha256` of each tar entry).

### Usage

```sh
knoll stats                                   # the running dens of every node, like docker stats
knoll stats --node build-box --sort memory    # one node, the highest memory first
knoll den stats dev                        # one den
knoll den stats dev --range 24h            # add the average and the highest value of the last 24 hours
knoll den stats dev --processes            # add the top processes (needs use on the den)
knoll node stats build-box                    # the node: host CPU, memory, disk, load, runtimes
```

The columns are CPU % (of the CPU limit of the den, else of the node), CORES (used / limit), MEM USAGE / LIMIT, MEM %, NET RX / TX and BLOCK R / W (bytes per second), PIDS and DISK (writable layer plus home volume). `--range` takes `1h`, `24h`, `7d`, `30d` or `1y`. Each command takes `--json`, and `--watch` (a new sample every 2 seconds, until Ctrl-C). A note under the table tells when a value has another meaning on this runtime, for example the PIDs of a gVisor den. A node that does not answer prints one line, and the others still list. See [Usage](usage.md).

### Activity log

```sh
knoll den activity dev                               # the newest 100 entries, oldest first
knoll den activity dev --since 2h --kind commands,file.upload --actor ana
knoll den activity dev --follow                      # print new entries until Ctrl-C
knoll den activity dev --detailed --json             # add input entries (needs manage), one JSON entry per line
knoll den activity status dev                        # mode, size, limits, disk estimate
knoll den activity mode dev detailed --retention 3   # asks first; --yes skips the question
knoll den activity mode dev basic --max-size 100
knoll den activity export dev --format csv           # saves dev-activity.csv; -o - prints it
knoll den activity verify dev                        # checks the hash chains; exit code 1 when one fails
knoll den activity delete dev --confirm dev          # deletes the entries; the delete itself is logged
```

The table shows TIME, ACTOR, ACTION, RESULT and TEXT. `--kind` takes groups (`lifecycle`, `commands`, `files`, `ports`, `display`, `secrets`, `input`, `log`) and action prefixes. `--since` takes a duration (`30m`, `2h`, `7d`) or an RFC 3339 time. The CLI sends `X-Knoll-Client: cli`, so its entries show as `CLI via <email>` or `CLI (local)`. Changes need `manage` on the den. Without a terminal, `mode ... detailed` needs `--yes`.

## Ports

Forward a TCP port of a den to your machine. The local Knoll hub (the app or `knoll serve`) listens, so the Knoll UI shows the forward too:

```sh
knoll den forward dev 8000                  # localhost:8000 -> dev:8000 until Ctrl-C
knoll den forward dev 8000:18080 5432       # localhost:18080 -> dev:8000, localhost:5432 -> dev:5432
knoll den forward dev 5432 --persist        # the hub keeps it, the command returns
knoll den forward dns 53:5353/udp           # UDP localhost:5353 -> dns:53
knoll den forward dev 3000 --bind 0.0.0.0   # on every interface
```

- Each argument is `<den port>[:<local port>][/udp]`. `/udp` forwards a UDP port (perl or python3 in the den). Without a local port (or with `0`), the hub takes the den port when it is free, else the next free port.
- `forward` enables a port that is not enabled. It does this at its start only, not when a forward comes back. The hub removes such a port after the last entrance that uses it ends. A port that `forward --into` or `expose` enabled stays enabled. See [When the hub removes a den port](ports.md#when-the-hub-removes-a-den-port).
- It prints one `Forwarding <local address> -> <den>:<port> (<mode>, id <id>)` line for each port.
- `--bind` sets the local address. The default is `127.0.0.1`.
- Without `--persist`, the forward is ephemeral. The command prints state and connection changes, and Ctrl-C removes the forward. When the forward stops elsewhere, the command exits with "no forwarded port is left".
- When the local hub restarts, the command makes its forwards again on the same local ports. See [When the hub restarts](ports.md#when-the-hub-restarts).
- With `--persist`, the hub keeps the forward, also after a restart. The command returns at once.
- Without a local hub, `forward` listens in its own process, and the UI does not show it. `--persist` then fails.

Open a port of one den inside another den with `--into` (a den entrance, see [Den entrances](ports.md#den-entrances)):

```sh
knoll den forward db 5432 --into app                     # app:5432 -> db:5432 until Ctrl-C
knoll den forward db 5432:15432 --into app --persist     # app:15432 -> db:5432, the node keeps it
knoll den forward dns 53/udp --into app --into-node build  # UDP app:53 -> dns:53, app is on node build
```

- Each argument is `<port of the den>[:<port in the --into den>][/udp]`. `--bind` sets the address in that den. The default is `127.0.0.1`.
- It needs the local hub. Two nodes must be in the same relay team.
- When the local hub, the relay or the node restarts, or the network has a short cut, the command holds its entrances again, or makes them again on the same ports.
- It prints one `Forwarding <den B>:<port> -> <den>:<port> (<mode>, ref n:<node>:<id>)` line for each port. The line also has `bind <address>` when the address is not `127.0.0.1`.
- Without `--persist`, the command holds the entrance and prints its changes. Ctrl-C removes it.
- `--into-node` selects the node of the `--into` den. Without it, the command looks for that den as for `<den>`.

Share an HTTP port of a den as a relay route (needs a routes host on the relay, see [Routes](routes.md)):

```sh
knoll den expose dev 3000 --route shop                         # team members, until Ctrl-C
knoll den expose dev 3000 --route shop --who link --persist    # prints the secret link one time
knoll den expose dev 3000 --route demo --who public --yes-public dev
```

- It prints `Route <url> -> <den>:<port>/<protocol> (<who>, <mode>, ref <ref>)`.
- Without `--persist`, Ctrl-C removes the route. With `--persist`, the relay keeps it: remove it with `knoll den forwards rm <ref>`.
- Without `--persist`, the command exits with an error when the route is removed elsewhere, or when the connection to the relay ends. See [When a relay entrance ends](ports.md#when-a-relay-entrance-ends).
- `--who` is `team` (default), `users` (with `--user` and `--group`), `link` or `public`. A public route needs `--yes-public <den name>`.
- The route options are in [Routes](routes.md#options). `--keep-path` keeps `/f/<team>/<name>` in the path of the app, `--no-path-fallback` turns off **Find absolute paths**, and `--idle-expiry 24h` stops the route after a day without use.
- The older flag `--strip-prefix` still works, and prints a note on stderr: `--strip-prefix=false` is `--keep-path`. It is not in the help.

Share a port as a public TCP or UDP port of the relay, or as a connect entrance for team members (see [Ports](ports.md#relay-ports)):

```sh
knoll den expose dev 25565 --relay-port any --name mc --yes-public dev --persist   # tcp://<relay>:<port>
knoll den expose dns 53 --protocol udp --relay-port 20053 --yes-public dns --allow-ip 203.0.113.0/24
knoll den expose db 5432 --connect db --persist                              # for team members
knoll connect acme/db                                                           # 127.0.0.1:5432 -> db:5432
knoll connect acme/db --local-port 15432 --profile work
```

- `--relay-port` takes a port of the relay range, or `any` for the lowest free port. A relay port is public: it needs `--yes-public <den name>` and takes `--allow-ip` and `--expires`, not `--who`. `--name` names it (1 to 40 characters `a-z`, `0-9` and `-`, default `port-<relay port>`).
- `--connect <name>` makes a connect entrance. `--who` is `team` (default) or `users` (with `--user` and `--group`).
- `--protocol udp` shares a UDP port. A route is TCP only.
- `knoll connect <team>/<name>` needs a sign-in to the relay, not a hub. It listens on `--bind` (default `127.0.0.1`) and `--local-port` (default the den port, else a free port), prints `Listening on <address> → <team>/<name> (<den>:<port>/<protocol>)`, and opens one WebSocket through the relay for each TCP connection or UDP flow. Ctrl-C ends it.

List and change the forwards of the local hub. The list shows the entrances of all five kinds:

```sh
knoll den forwards                           # ID KIND DEN REMOTE ADDRESS ACCESS MODE STATE CONNS BYTES IN/OUT BY MESSAGE
knoll den fwd dev --kind route --protocol tcp     # the forwards of one den, filtered
knoll den forwards --into app                # the den entrances that listen in app
knoll den forwards stop a1b2                 # a ref (m:a1b2..., n:<node>:be_...), an id or a unique id prefix
knoll den forwards start a1b2
knoll den forwards edit a1b2 --local-port 18080 --bind 127.0.0.1 --mode persistent
knoll den forwards edit n:n1:e1 --idle-timeout 2m      # a den or UDP machine entrance: idle connections and UDP flows close
knoll den forwards edit r:p:t:e1 --who users --user ann@example.com --group g1
knoll den forwards edit r:p:t:e1 --who link --new-link  # prints the new secret link one time
knoll den forwards edit r:p:t:e1 --allow-ip "" --no-websocket --req-header set:X-Env=dev
knoll den forwards rm a1b2
```

- Each entrance is one line. `ADDRESS` is where the entrance accepts traffic:

  | Kind | `ADDRESS` |
  | --- | --- |
  | `machine` | The local address, for example `127.0.0.1:8000` |
  | `den` | `<listen den>:<port>` |
  | `route` | The route URL |
  | `relay_port` | `tcp://<host>:<port>` or `udp://<host>:<port>` |
  | `connect` | `knoll connect <team>/<name>` |

- `DEN` is the target den. For a relay entrance, the relay lists only the den id: the command gets the name from the den list of the node. When the node does not list the den, the column shows the id.
- `ACCESS` is who may use a relay entrance: `team`, `users`, `link` or `PUBLIC`. A relay port is always `PUBLIC`. A machine or den entrance shows `-`.
- `CONNS` is the open TCP connections, or the UDP flows (`2 flows`). `BYTES IN/OUT` is the traffic since the start.
- `--kind` is `machine`, `den`, `route`, `relay_port` or `connect`. `--protocol` is `tcp` or `udp`. A den argument keeps only the forwards to that den. `--into <den>` keeps only the den entrances that listen in that den (**Ports into other dens** in the UI).
- `stop`, `start`, `edit` and `rm` take a ref, an id or a unique id prefix. `rm` has the alias `remove`.
- Without a local Knoll hub, `forwards` and its commands use the relay of the profile or of `--url`. There they show and change only the relay entrances of the team: routes, relay ports and connect entrances.
- `edit` changes a forward as **Edit** in the Ports tab does. A flag that is not given keeps its value:

  | Kind | Flags |
  | --- | --- |
  | `machine`, `den` | `--local-port` and `--bind` (only while the forward has no listener: stopped, disabled, error), `--mode` (`persistent` or `ephemeral`), `--idle-timeout`. A machine entrance takes `--idle-timeout` for UDP only: a running one listens again on the same port, so open flows end. The idle time of a TCP machine entrance is `knoll serve --port-idle-timeout`. |
  | `route`, `relay_port`, `connect` | `--who`, `--user`, `--group`, `--allow-ip`, `--expires`, `--idle-expiry` (`0` turns it off), `--new-link` (who `link`: a new secret link, the old one stops working), `--idle-timeout` |
  | `route` | The route options of `expose` (`--keep-path`, `--no-path-fallback`, `--add-prefix`, `--rewrite`, `--host-header`, `--origin`, `--origin-sni`, `--tls-verify`, `--req-header`, `--resp-header`, `--no-redirect-rewrite`, `--no-cookie-rewrite`, `--connect-timeout`, `--no-websocket`). `--idle-timeout` is the idle time of the app. |

- A list flag (`--user`, `--group`, `--allow-ip`, `--rewrite`, `--req-header`, `--resp-header`) replaces the list. Give it with `""` to clear the list. `--expires ""` removes the expiry. A boolean route flag takes `=false` to turn the option back on, for example `--no-websocket=false`.
- A change to who `public` needs `--yes-public <den name>`.

Manage the ports of a den:

```sh
knoll den ports dev                          # PORT NAME HTTP ENABLED CONNS
knoll den ports enable dev 8000 --http --name web
knoll den ports enable dns 53/udp             # a UDP port
knoll den ports url dev 8000                 # a link any HTTP client can fetch
knoll den ports url dev 8000 --via relay     # a link through the relay of the node (on the routes host when it has one)
knoll den ports url dev 8000 --via relay --keep-path   # the app gets the full path /f/<team>/<name>/...
knoll den ports url dev 8000 --browser       # the link for a browser tab
knoll den ports disable dev 8000             # closes its connections at once
knoll den ports rm dev 8000
```

- `ports` also shows a `LISTENING` line: the ports with a listener in the den that are not enabled.
- `ports url` enables the TCP port and marks it HTTP first, as the UI does. A UDP port gets no proxy URL. The link needs no other sign-in. It expires after a day without use.
- `--via local` makes the link through the local hub (**This machine** in the UI). It needs the local hub. `--via relay` makes it through the relay of the node (**Relay**). Without `--via`, the hub or relay that the command talks to makes the link. See [Proxy URLs](ports.md#proxy-urls).
- On a relay with a routes host, a link through the relay is the [Relay link](ports.md#the-relay-link) of the UI: a secret link `https://<route address>/f/<team>/<den>-<port>/` that stops after a day without use. The command prints the route ref on stderr. A second call gives the same route a new link. Without a routes host, without `expose.link`, or on an older relay, it prints the `/p/` link and the reason on stderr.
- `--json` prints JSON. For `ports`, the JSON is `{"ports": [...], "listening": [...]}`.

See [Ports](ports.md).

### Files

`knoll fs` works with the files of a den. Write a den path as `<den>:<path>`, the same as `den cp`. A relative path is under `/home/knoll`. `fs ls` and `fs du` also take a bare den name for `/home/knoll`.

```sh
knoll fs ls [-a] [-l] [--json] <den>[:<path>]          # -a: dot files, -l: MODE OWNER SIZE MODIFIED NAME
knoll fs stat [--json] <den>:<path>                    # a link shows as a link, with its target
knoll fs mkdir <den>:<path>...                         # makes missing parent folders
knoll fs mv [-f] <den>:<from> <den>:<to>            # one den only
knoll fs cp <src> <dst>                                   # the same command as `knoll den cp`
knoll fs rm [-r] [-f] <den>:<path>...
knoll fs chmod <mode> <den>:<path>                     # octal mode, for example 644 or 0755
knoll fs du [--json] <den>[:<path>]
```

- `fs ls` shows folders first, with a trailing `/`. With `-l`, a link shows as `name -> target`.
- `fs mv` and `cp`: when the destination is an existing folder or ends in `/`, the source keeps its name inside it. `fs mv` does not replace an existing destination unless you add `-f`.
- `fs rm` needs `-r` for a folder with content. With `-f`, a missing path is not an error.
- Add `--root` to any `fs` command or to `den cp` to act as root, not as the den user. Through a relay, `--root` needs `manage` on the den. When the den user has no permission, the error tells you to add `--root`.

`cp` copies files and folders:

```sh
knoll den cp ./report.pdf dev:/tmp/         # file to a den
knoll den cp ./src dev:project/             # folder to /home/knoll/project/src
knoll den cp dev:project ./backup           # folder back to this machine
knoll den cp dev:/etc/hosts desk:/tmp/      # den to den
knoll den cp dev:notes dev:notes-old        # in one den, the den copies the files
tar cz src | knoll den cp - dev:src.tgz     # standard input (files only)
```

A folder goes as a `tar.gz` stream, with modes and symbolic links. Other file types stay behind. A folder download refuses an archive member with an absolute path, a `..` part, or a link that points out of the target folder. In one den, `cp` replaces an existing file but not an existing folder.

### Screenshots and recordings

```sh
knoll den screenshot desk -o desk.png              # a PNG on this machine
knoll den screenshot desk --remote /data/shots     # a PNG on the node host; prints the node path
knoll den record desk                              # the node writes the video into its default folder
knoll den record desk --remote /data/videos --name demo-{date} --max-duration 10m
knoll den record desk --local ~/Movies/ --format webm --fps 10 --scale 0.5
knoll den record ls desk                           # ID WHERE STATE SIZE DURATION PATH
knoll den record stop desk rec_1a2b3c4d5e6f
knoll den record download desk rec_1a2b3c4d5e6f -o demo.mp4
knoll den record rm desk rec_1a2b3c4d5e6f --yes
```

- `record` works on a running `desktop` den. The video has no audio: the desktop has no audio source.
- Without `--local` or `--remote`, the node writes the file into `$KNOLL_HOME/recordings/<den>` on the node host. The recording continues after the command ends, also when you sign out. It stops on `record stop`, on a limit, or when the den stops.
- `--remote <dir>` and `screenshot --remote <dir>` write into a folder on the node host. The folder must be in the default folder or in an allowed folder of the node. Other folders fail with `forbidden`, and the error lists the folders the node accepts. A manager of the node sets the allowed folders:

  ```sh
  knoll node folders ls laptop                  # the default folder and the allowed folders
  knoll node folders add laptop /data/videos    # needs manage; the folder must exist on the node host
  knoll node folders rm laptop /data/videos
  ```

- `--local <file or folder>` writes the file on this machine. When the local Knoll runs, it writes the file in the background, and the command returns at once. Without the local Knoll (the CLI talks to a relay), the command writes the file itself until Ctrl-C or a limit, then prints the file. On Ctrl-C or a limit, the node finishes the video first, so the file gets the last frames. This takes at most 30 seconds.
- `--name` sets the file name without the extension. It can use `{den}`, `{date}` and `{time}`. The default is `{den}-{date}-{time}`. An existing file is never replaced: `-1`, `-2` … are added.
- `--format` is `mp4` (default) or `webm`. `--fps` is 1-30 (default 15). `--scale` is 0.25-1 (default 1). `--max-duration` (for example `10m`) and `--max-size` (for example `500MB`) stop the recording.
- `record ls` shows the node recordings and the recordings of this den on this machine. `stop`, `rm` and `download` take the recording id. `download --part N` gets a later part: a node restart starts a new part.
- Recording and `screenshot --remote` need `use` on the den. A viewer gets `forbidden`.
- `--json` prints the recording, the list, or `{path, bytes}`.

See [Recording](recording.md).

### Desktop input

```sh
knoll den input desk type "hello world"                     # into the focused window
knoll den input desk type --file notes.txt --typing human   # --file - reads standard input
knoll den input desk type "s3cret" --typing fixed --delay-ms 120
knoll den input desk keys "ctrl+a Delete Return"
knoll den input desk click 640 400 --button right           # --double for a double-click
knoll den input desk move 640 400
knoll den input desk move 640 400 --motion linear-ease --duration 250ms
knoll den input desk click 640 400 --motion human         # also with --double, and on drag
knoll den input desk drag 100 100 400 300
knoll den input desk scroll 640 400 down --steps 5
```

- Coordinates are pixels of a screenshot, (0, 0) is the top-left corner.
- `keys` takes xdotool key names joined with `+`, at most 9 in one combination. A blank separates the keys of a sequence. A symbol such as `&` and a key code from 8 to 255 also work.
- `--typing` sets the wait between keys of `type` and `keys`: `immediate` (default), `fixed` or `human`. `--delay-ms` is for `fixed`. `--min-ms`, `--max-ms` and `--pause-ms` are for `human`. In this mode, `type` also waits longer before a rare symbol such as `&` or `^`. A flag of another mode is an error. See [Typing speed](agents-mcp.md#typing-speed) for the defaults and the measured timing.
- The command returns when the typing ends. The estimated time of one action can be at most 5 minutes. The run itself can take longer. A text over the limit fails before the first key: split it or choose a faster mode. `immediate` accepts every text of up to 10,000 characters, because its limit counts 12 ms for each key. In the other modes, a key that takes longer than its wait counts with its real time, so a very short wait does not always help. Characters outside ASCII can count more.
- Characters outside ASCII, for example `ü` or `中`, need `python3` in the den. So do ASCII characters that the keyboard layout of the den does not have, for example `^` with the layout `de`, and key names such as `F13` or `XF86AudioPlay`. In a text with more than 10 different ones, an app that is busy for more than about 0.25 s can get a wrong character. See [Characters outside ASCII](agents-mcp.md#characters-outside-ascii).
- The `type` and `keys` commands for one den run one after the other. A second one waits until the first one ends. After a crash of the node, the old text can go on, and the next one can mix with it.
- Ctrl-C stops the typing at once, and also ends the wait. The node log gives the number of keys it sent.
- `--json` prints `{keys, mode, duration_ms}`.
- `--motion` sets how the pointer goes to the target of `move`, `click` (also `--double`) and `drag` (to the start, then the drag itself): `instant` (default), `linear`, `linear-ease` or `human`. `--duration` (20ms to 10s) and `--rate` (pointer positions a second, 10 to 1000, default 120) are for all three moving modes. `--curvature`, `--jitter`, `--speed-variance` and `--precision` are for `human`. See [Mouse motion](agents-mcp.md#mouse-motion) for the model, the defaults and the measured timing.
- The click is always exactly on the target. Ctrl-C stops a move at once. The node log gives the number of steps it sent and where the pointer stopped.
- With `--json`, a move prints `{mode, duration_ms, steps, steps_per_sec, final}`.

## Nodes and links

A link attaches a node to one team on one relay. A node can have many links.

```sh
knoll link add                                   # link this node with the current profile and team
knoll link add --profile work --team build
knoll pair                                       # on a signed-in machine: print a pairing code
knoll link add --relay https://relay.example.com --code ABCD-EFGH   # on a node without an account
knoll link ls
knoll link set-url 3f9c2a1b7d4e https://relay.example.com   # the relay has a new URL: keep the link and its dens
knoll link rm 3f9c2a1b7d4e                                  # leave the team and DELETE the dens of the link
knoll link move-dens 5b0e77c1a2d3 --to 3f9c2a1b7d4e         # move the dens of a lost link to a link of this node
knoll link move-dens 5b0e77c1a2d3 --local                   # or make them local dens
```

When `knoll serve` runs, link changes apply at once. Else the next `knoll serve` connects the links.

- `set-url` changes only the relay URL of a link. The link keeps its id, node token and dens. Knoll first makes sure that the new URL is the same relay and team. If the check fails, nothing changes. See [Move a relay to a new URL](relay.md#move-a-relay-to-a-new-url).
- `set-url` changes one link. Each link of the relay needs its own `set-url`.
- `ls` also shows the lost links. See [Dens without a link](#dens-without-a-link). `ls --json` prints only the links.
- `add --team` takes the id, the slug or the name of a team of the profile. If several teams have the value, it stops and lists them. See [How Knoll finds a team](#how-knoll-finds-a-team).
- `add` with a profile renews the link of the same team at the same URL, and keeps its id and dens. If the node has a link to that team at another URL, `add` stops before it changes anything. The error gives the commands for the two solutions.
- `add` with a pairing code cannot stop there, because the code names its team only after the registration. It makes a second link, and the first link cannot connect any more. To repair the first link, sign in at its URL and run `knoll link add` with that profile.
- `set-url` and `add` refuse an `http://` URL that is not loopback, unless you set `--insecure-relay` or `KNOLL_INSECURE_RELAY=1`. When `knoll serve` runs, its own setting decides, and the flag of the command is not sufficient. Start `knoll serve` with `--insecure-relay` or `KNOLL_INSECURE_RELAY=1`.
- `rm` deletes all dens of the link, with all files in them. It shows the number of dens and asks first. `--yes` skips the question. If the link got a new den after the count, `rm` removes nothing and says so: try again, or use `--yes` to delete all its dens. When no `knoll serve` runs, the next start deletes the dens that the link had when `rm` started, when the engine that has their containers is in use. A den that comes later stays as a lost link. Ctrl-C does not stop a removal that a running `knoll serve` does: the command says so, and the dens can go. When dens are still there after the command, for example because their runtime is off, the command says so. It also says if `knoll serve` deletes them later, or if they stay as a [lost link](#dens-without-a-link).

Tags and names of nodes and dens are kept on the relay, per team:

```sh
knoll node ls
knoll node tag build-box --add prod,gpu
knoll node rename build-box builder
knoll den tag dev prod
```

### Versions and upgrades

`knoll node ls` shows the Knoll version of each online node in `VERSION`, and `0.3.0 -> 0.3.1` when a newer version exists for its update channel.

```sh
knoll node upgrade build-box          # ask, start the upgrade job, wait until the node runs the new version
knoll node upgrade build-box --yes --no-wait
knoll relay ls                        # the relays of your profiles: version, update, signup, operator
knoll relay upgrade work              # relay operator: update the relay of profile "work"
knoll upgrade --all                   # every node and relay host that you may upgrade, then this machine
knoll upgrade --all --yes
```

`knoll node upgrade` needs the `upgrade` action on the node. The node restarts into the new version; its dens keep running. The upgrade fails while a job runs or waits on the node that the restart cancels, for example a build of a den image: the error tells which job. The upgrade waits at most 6 hours, from the first refusal. After that, the next try runs, and the restart cancels the job. No upgrade waits for a job that runs, or waits in the queue, for more than 6 hours: `knoll node upgrade` names it before the question, but `knoll relay upgrade` and `knoll upgrade --all` do not. A node with Knoll 0.3.1 or older refuses only for a runtime job, unless a `knoll serve` or the app on your machine looks at its jobs first. It cannot see a clone of a den that your team may not see. The same rule applies to `knoll relay upgrade` and to each target of `knoll upgrade --all`. See [Jobs that run during an update](updates.md#jobs-that-run-during-an-update). A node that Knoll cannot update itself (Homebrew, the `.deb` package, a container) prints the command to run on that machine. A node that also runs the relay (`knoll serve --relay-host`) upgrades as the relay: it is the same upgrade as `knoll relay upgrade`, and it needs the relay operator role. The question says that the relay restarts too.

When the new version does not start, the target goes back to its old version. `knoll node upgrade` and `knoll relay upgrade` then end with exit code 1 and the reason, for example "Update failed, back on v0.3.90: v0.3.91 did not answer within 2m0s". `knoll upgrade --all` shows the reason at the target.

`knoll upgrade --all` runs through the Knoll of this machine (`knoll serve` or the app). It prints the plan, asks once, and prints a line for each change of a target:

1. The nodes, three at a time.
2. The relay hosts and the nodes that restart a relay, one at a time. A node that also runs a relay upgrades once, as the relay.
3. This machine, last. Its Knoll restarts, and the command waits for the new version.

A target that is offline, already on the newest version, or that you may not upgrade is skipped, and the plan and the summary say why. A failed target does not stop the others. The command exits 1 when a target failed: run it again to try the failed targets again. Ctrl-C cancels the targets that did not start. Each relay restart drops its nodes and users for a few seconds.

A node that cannot read the releases gets the release files of this machine. The GitHub token of this machine never leaves it. When the node still answers that it needs a token (for example a Homebrew tap that downloads with a token), set the token on that machine: **Settings**, **Updates**, or `KNOLL_RELEASE_TOKEN`.

When a command needs an endpoint that the node does not have, the CLI names the Knoll version it needs and the command that upgrades the node, in place of a raw 404.

### Move the server into the app (macOS)

```sh
knoll move-server --to app        # the desktop app runs the server in place of the launchd service
knoll move-server --to service    # the way back
```

Quit Knoll before you run `--to app`: with an open app, the command changes nothing. The command moves the server of this Mac between the launchd service of `install.sh --service` and Knoll.app. It checks all conditions first, and then asks one time (`--yes` skips the question). When a step fails, it puts the old server back and exits with 1. When the command was interrupted, run it again.

`--app <path>` gives the path of Knoll.app. The default is `/Applications/Knoll.app`, then `~/Applications/Knoll.app`. The command works only with the state folder `~/.knoll`, because the app always uses this one. See [Run the relay in the desktop app](relay.md#run-the-relay-in-the-desktop-app).

### Dens without a link

Knoll keeps the links in `config.json`. When this file is gone, empty, old or changed by hand, a link can be missing there while its dens are still on the machine. Such a link is a lost link. Knoll keeps its dens: only `knoll link rm`, a sign-out or **Remove** in the UI deletes the dens of a link. The log of `knoll serve` has a warning for each lost link at each start, and `knoll den ls` shows `lost link` in the column `TEAM`.

You can use these dens on this machine, but their team cannot. A den with team secrets does not start, because Knoll cannot reach the relay of the link. The ways out are:

| You want to | Do this |
|---|---|
| Give the dens back to their team | Stop `knoll serve`, restore the `config.json` that has the link, and start `knoll serve`. If you already linked this machine to the same team again, move the dens to the new link instead. |
| Give the dens to a team of another link | `knoll link move-dens <lost id> --to <link id>` |
| Keep the dens for this machine only | `knoll link move-dens <lost id> --local` |
| Delete the dens | `knoll link rm <lost id>` |

- `move-dens` needs a running `knoll serve`. It moves all dens of the lost link, or none.
- After a move with `--to`, the members of the new team can use the dens, with all files and recordings in them. The command asks first. `--yes` skips the question.
- Before a move with `--to`, stop all dens of the lost link. A den that runs can have secrets of its old team in memory. If a den runs, the command moves nothing and names the dens that run. A move with `--local` also moves dens that run.
- A move with `--to` also needs the containers of all dens. If the container of a den is in another Docker engine, the den can run there. Set the Docker endpoint again (`knoll runtime default docker --endpoint <url>`), move the dens with `--local`, or remove the den with `knoll den rm --forget` when that engine is gone.
- Knoll detaches the team secrets, and removes the den entrances that team members made. Secret values in files and in environment variables stay in the dens. Before a move with `--to`, delete such files. If an environment variable has a secret value, change this value at its source, or delete the den.
- The new team sees only the activity after the move, and it cannot delete the activity log or change its settings. You can do both on this machine.
- A new link to the same team gives this machine a new node token. The relay refuses the token in an older `config.json`, so a restore of that file does not connect the link. Use `move-dens --to` with the new link.
- A lost link with the status "removed" is a link that you removed, but some of its dens are still there. `knoll serve` deletes the dens that the link had when you removed it, as soon as their runtime answers. If their containers are in another engine, the dens wait until Knoll uses that engine. Dens that came later stay, and the status says so. A move keeps all of them.

CAUTION: Knoll v0.3.1 and older delete the dens of each lost link at their start. Before you go back to such a version, move these dens with `--local`, or delete them. If you moved dens with `--to`, delete their activity logs first, because v0.3.1 shows all entries to the new team. Do not start v0.3.1 with a backup that is older than one of your links: it deletes the dens of that link too.

## Permission rules

Owners and managers do not need rules. For members and viewers, a rule allows or denies actions. A matching deny wins over an allow.

| Part | Values |
|---|---|
| Subject | `user:<email>`, `group:<name>`, `role:member`, `role:viewer`, `everyone` |
| Resource | `node:<node>`, `den:<node>/<den>`, `node-tag:<tag>`, `den-tag:<tag>`, `nodes:*`, `dens:*`, `secret:<name>`, `secret:*`, `secret-tag:<tag>` |
| Action | nodes and dens: `view`, `use`, `create`, `delete`, `manage`. Secrets: `list`, `use`, `read`, `write`, `delete`, `manage` |

Examples:

```sh
knoll group create ops --member ann@example.com --member bob@example.com
knoll rule add --subject group:ops --resource den-tag:prod --allow view,use
knoll rule add --subject role:member --resource node:build-box --deny create
knoll rule add --subject everyone --resource dens:* --allow view --note "read-only demo"
knoll rule add --subject group:ops --resource secret-tag:prod --allow use
knoll rule ls
knoll rule rm r12
```

Without a rule, a member can view nodes and create dens on them, and view the dens of others. A member can do everything with the dens that they created. To change these defaults:

```sh
knoll team defaults --node-actions view,create --den-actions view
knoll team defaults --secret-actions list,use
```

## Team secrets

A team secret keeps a password, token or key on the relay. The relay encrypts it with its master key. Attach a secret to a den, and the den gets the value at each start. Lists never show values.

```sh
printf %s "$DB_PASSWORD" | knoll secret set db-password --tag prod
knoll secret set tls-key --file ./tls.key --expires 2027-01-01
knoll secret set api-token --generate --length 40
knoll secret ls
knoll secret show db-password
knoll secret get db-password --reveal
knoll secret get tls-key --reveal --out tls.key
knoll secret versions db-password
knoll secret restore db-password 3
knoll secret access db-password
knoll secret access db-password --allow use --subject group:ops
knoll secret access db-password --remove r12
knoll secret audit db-password
printf %s "$OTPAUTH_URI" | knoll secret set github-otp --totp
knoll secret otp github-otp
knoll secret rm db-password
```

| Command | What it does |
|---|---|
| `secret ls` | Lists the secrets you may see: name, kind (plain, or TOTP with issuer, account, digits and period), version, tags, expiry, how many members may use it, your actions. |
| `secret show <name>` | Shows the metadata of one secret. |
| `secret set <name>` | Creates a secret, or gives it a new version or new metadata. `--totp`: the value is an otpauth URI or a base32 seed. `--plain` makes a TOTP secret plain again. |
| `secret otp <name>` | Shows the current code of a TOTP secret: the code on stdout, `valid for N s` on stderr. It needs `use`, not `read`, and writes an audit entry. `--json` gives the full answer. |
| `secret get <name> --reveal` | Shows the value. It needs `read` and writes an audit entry. |
| `secret versions <name>` | Lists the kept versions. |
| `secret restore <name> <version>` | Makes a new version with the value of an old version. |
| `secret access <name>` | Shows the rules as sentences and the actions of each member. Adds or removes rules on this secret. |
| `secret audit [name]` | Shows the audit log of a secret, or of the team (owner or manager). |
| `secret rm <name>` | Deletes a secret and all its versions. |

`set` does not take the value as an argument, because the shell history and the process list keep arguments. Give the value on stdin, with `--file <path>`, or with `--generate`. On a terminal, `set` asks for the value and does not show it. One trailing newline on stdin is removed. A value that is not UTF-8 text is sent as binary. `--expires` takes a date (`2027-01-01`) or days (`30d`). `--clear-expiry` removes the expiry.

`get` without `--reveal` stops with an error. A binary value needs `--out <file>`, or an output that is not a terminal. `--out` writes the file with mode 0600.

`rm` asks you to type the name of the secret. Without a terminal, add `--yes`.

Attach secrets to a den:

```sh
knoll den create --kind shell --secret-env DB_PASSWORD=db-password --secret-file tls-key@2:server.key
knoll den secrets dev                                   # show the attached secrets
knoll den secrets dev --secret-env DB_PASSWORD=db-password
knoll den secrets dev --clear
```

`--secret-env NAME=secret[@version]` puts the value in the variable `NAME`. Login shells and terminals read it from `/run/knoll/secrets.env`. `--secret-file secret[@version][:filename]` writes the value to `/run/knoll/secrets/<filename>` (default: the secret name). Without `@version`, each start takes the current version. Both flags are repeatable. `den secrets` replaces the whole list, and the change applies on the next start. Attaching needs `use` on each secret and `manage` on the den. Secrets need a team on a relay: a local den cannot have them.

Put a secret into a running den, without a restart. You need `use` on the den and on the secret, not `read`. The value never comes to your machine:

```sh
knoll den secret desk db-password --clipboard               # the den clipboard; --clear-after 30s (0 keeps it)
knoll den secret dev db-password --file                     # /tmp/knoll-secret-db-password, 0600; --delete-after 10m
knoll den secret dev db-password --file /home/knoll/.pgpass --delete-after 0
knoll den secret desk db-password --type                    # types it into the focused window
knoll den secret desk github-otp --type                     # a TOTP secret: types the current code
knoll den secret dev github-otp --file --value secret       # the otpauth URI, not a code
```

`--file` takes a path as `--file=<path>` or as the third argument: `/run/knoll/secrets/<name>`, or a path in `/tmp` or `/home/knoll`. The output shows the path and a line for the shell, for example `export DB_PASSWORD="$(cat /tmp/knoll-secret-db-password)"`. `--clipboard` and `--type` need a desktop den and a text secret. `--type` takes about 5 s longer when the secret has characters outside ASCII or characters that the keyboard layout of the den does not have. For a TOTP secret, `--value otp` (default) puts the current code, and Knoll clears the clipboard or deletes the file when the code expires. `--value secret` puts the otpauth URI. See [Use secrets in a running den](secrets.md#use-secrets-in-a-running-den) and [TOTP secrets](secrets.md#totp-secrets).

Secret actions are `list`, `use`, `read` (reveal the value), `write`, `delete` and `manage` (rules and audit). Members get `list` and `use` by default. Change the default with `knoll team defaults --secret-actions list,use`.

## MCP for AI agents

`knoll mcp` serves the Knoll tools over the Model Context Protocol (MCP) on standard input and output. It uses the same target rules and profiles as the CLI.

Add it to an agent, for example Claude Code:

```sh
claude mcp add knoll -- knoll mcp
claude mcp add knoll-ops -- knoll mcp --profile work --team ops
```

Or add it to a JSON configuration:

```json
{
  "mcpServers": {
    "knoll": { "command": "knoll", "args": ["mcp", "--profile", "work"] }
  }
}
```

The tools include `list_teams`, `list_nodes`, `list_dens`, `prepare_node`, `list_jobs`, `cancel_job`, `create_den`, `exec`, `read_file`, `write_file`, the file tools (`list_files`, `stat_file`, `make_dir`, `move_path`, `delete_path`), `screenshot`, the desktop input tools and the recording tools (`start_recording`, `stop_recording`, `list_recordings`). A tool error has the message of the API, for example a `forbidden` or `quota_exceeded` error, and the next step. The full list is in [Agents and MCP](agents-mcp.md).

To serve MCP over HTTP:

```sh
KNOLL_MCP_TOKEN=$(openssl rand -hex 16) knoll mcp --http 127.0.0.1:17010
```

The endpoint is `http://127.0.0.1:17010/mcp`. Clients send `Authorization: Bearer <token>`. Do not serve it on a public address without a token.

## AI agents

`knoll agents` installs the Knoll skills and the Knoll MCP server into the AI agents of this machine, and removes them. It never starts an agent: it only writes files.

```sh
knoll agents detect
knoll agents status [--json]
knoll agents install claude-code codex       # or --all: every agent found
knoll agents install --all --dry-run         # print the file changes only
knoll agents remove omp [--skills-only | --mcp-only]
knoll agents update
```

Settings key `agents_auto_update` (default `on`) refreshes what Knoll installed after an update. See [Agents and MCP](agents-mcp.md#set-up-your-ai-agents).

## Operators

The relay operator (`--owner-email` of the relay) manages the relay with `knoll admin`. Anyone else gets `forbidden`. Each command takes `--json`. The commands that delete or unlink ask first, `--yes` skips the question.

| Command | What it does |
|---|---|
| `knoll admin users` | Lists every user: email, name, state, operator, teams, last seen, created |
| `knoll admin users create <email> [--name N] [--team T --role R]` | Makes a user with no password and prints a one-time sign-in link (7 days, one use). Without `--team`, the user gets an own team. |
| `knoll admin users reset <user>` | Ends the sessions of the user, clears the password, prints a new sign-in link |
| `knoll admin users delete <user>` | Deletes the user. Teams where the user is the only member go too. |
| `knoll admin disable <user>`, `knoll admin enable <user>` | Disables or enables a user. Disabling ends the sessions and stops the API tokens. |
| `knoll admin teams` | Lists every team. `LIMITS` shows the own entrance limits of a team, or `default` |
| `knoll admin teams create <name> [--slug <slug>] [--owner <user>]` | Makes a team. The owner is a user id or email; default: you. |
| `knoll admin teams rename <team> <name>` | Renames a team |
| `knoll admin teams transfer <team> <user>` | Makes the user the owner. The other owners become managers. |
| `knoll admin teams delete <team>` | Deletes a team and unlinks its nodes |
| `knoll admin teams limits <team> [--bandwidth MB] [--connections N] [--requests-per-min N] [--default]` | Shows or sets the own entrance limits of a team (its `public` and `link` entrances), over the relay defaults. A flag that is not given keeps its value. `--bandwidth` is in MB/s (1 MB = 1,000,000 bytes). `--default` removes the own limits. |
| `knoll admin nodes` | Lists every node registration |
| `knoll admin nodes unlink <team> <node>` | Removes a node from a team. Its tunnel closes. `<team>` is a team id, slug or name. |
| `knoll admin signup`, `knoll admin signup set open\|invite\|closed\|default` | Shows or sets the signup mode. `default` uses the `--signup` flag of the relay again. |
| `knoll admin entrances`, `knoll admin entrances set [--modes M] [--routes-url U] [--relay-ports a-b] [--bandwidth MB] [--connections N] [--requests-per-min N]` | Shows or changes the entrance settings, as the Entrances card of the relay settings does: the modes that are on (`team`, `link`, `public`, `port`, `connect`), the routes host, the relay port range and the default limits of each team. `""` for `--routes-url` or `--relay-ports` uses the relay flag again. `0` is no limit. |
| `knoll admin usage` | Totals of the relay |

A `<user>` is a user id or an email. A `<team>` is a team id or slug. See [Relay](relay.md#manage-the-relay) for what each action does. `knoll relay upgrade [profile]` updates the relay host (it asks first: every node and user loses the relay while it restarts). With a running `knoll serve` on this machine, the upgrade goes through it, as for a node: the relay host gets the release files of this machine when it cannot read the releases.

The operator also manages the master key of the team secrets:

```sh
knoll admin secrets status
knoll admin secrets stores
knoll admin secrets use keychain
knoll admin secrets unlock
knoll admin secrets lock
knoll admin secrets rotate-key
knoll admin secrets export-backup --out knoll-secrets.backup
knoll admin secrets import-backup knoll-secrets.backup
knoll admin secrets audit --secret db-password
```

`status` shows the key store, its health, where the key is, the key dates and the secret counts. `stores` lists each store with **available** or the reason why not, and the host commands for `systemd-creds` when the relay needs root for it. `use <store>` chooses the store: the relay saves the choice, and it replaces `--secrets-store`. A loaded key moves to the new store. `use --flag` lets the flag decide again. `use file` without a passphrase file on the relay asks for a new passphrase two times. Then secrets stay locked after each restart until `unlock`. `lock` removes the key and the passphrase from the relay memory. `rotate-key` makes a new master key, encrypts every version again and removes the old key. Old backups do not open the secrets after a rotation. `migrate --to <store>` is the older form of `use`. For `file`, its `--passphrase-file` is a path on the relay host. `export-backup` seals the key ring with a passphrase. `import-backup` loads a backup, for example when the key is missing on a new host.

A passphrase never goes in an argument. The prompt hides it and asks two times for a new one. `--passphrase-file <path>` reads the first line of a local file. Without a terminal, the commands read the first line of stdin. A passphrase needs 12 characters or more.

Keep the backup file and its passphrase apart. Without the master key or a backup, nobody can read the secrets, the relay operator included.

## Licenses

```sh
knoll licenses               # the license summary, the no-warranty statement and NOTICE
knoll licenses license       # the Apache License 2.0
knoll licenses notice        # NOTICE
knoll licenses third-party   # the licenses of the Go modules and npm packages in Knoll
```

Each program contains these files. See [Licenses](licenses.md).
