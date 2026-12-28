<p align="center">
  <img src="desktop/assets/icon.svg" alt="Knoll logo" width="96" height="96">
</p>

<h1 align="center">Knoll</h1>

<p align="center">
  <b>Isolated Linux desktops and shells, called dens, for people and AI agents. On your own machines.</b>
</p>

<p align="center">
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue.svg"></a>
  <a href="go.mod"><img alt="Go 1.26+" src="https://img.shields.io/badge/go-1.26%2B-00ADD8.svg"></a>
  <a href="https://github.com/mburakdonmez/knoll/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/mburakdonmez/knoll"></a>
</p>

<!-- dist-readme:start -->
Knoll runs **dens** on **nodes**. A den is a Linux container with an XFCE desktop that you see and control in the browser, or with a shell only. A node is one of your machines. An AI agent uses the same dens through the CLI or the MCP server.

One binary, `knoll`, is the runner, the local UI and API, the CLI, the MCP server and the relay.
<!-- dist-readme:end -->

Knoll is in version 0.x: the API and the file formats can still change between minor versions.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/den-desktop-dark.png">
  <img alt="The page of a desktop den in the Knoll UI: an XFCE desktop with Firefox and a terminal, in the browser" src="docs/images/den-desktop.png" width="1280">
</picture>

## Why Knoll

- **Your hardware, your data.** Dens run on your laptop, workstation or server. No Knoll server sees your files unless you send traffic through a relay that you choose.
- **Real isolation.** Dens run under gVisor (`runsc`) when the runtime has it. The built-in runtime installs gVisor for you on macOS, Linux and Windows.
- **Made for agents.** `knoll mcp` gives an agent tools to create and clone dens, run commands, read and write files, take screenshots, record the screen, click and type.
- **One-click agent setup.** Knoll finds the AI agents on your machine (Claude Code, Codex, omp, Cursor, Copilot CLI, VS Code, Gemini CLI and more) and installs its skills and its MCP server into them: **Settings** → **AI agents**, or `knoll agents install --all`.
- **Teams from anywhere.** A relay connects your nodes to your team. Roles, groups, tags and allow or deny rules control who can do what.
- **Self-host everything.** Every feature works on your own relay, with no limits, under Apache-2.0.

## Features

- Desktop dens (XFCE over VNC in the browser) and shell dens, with display, terminal, files, logs, ports and activity tabs
- [Clone a den](docs/cli.md#clone-a-den) to the same node or another node, and temporary dens that **Delete when stopped**
- [Ports](docs/ports.md): forward TCP and UDP ports, open a web app of a den through a proxy URL, share it as a [relay route](docs/routes.md) or a relay port
- [Team secrets](docs/secrets.md), encrypted on the relay, as env variables or files in a den, with TOTP codes and an audit log
- [Usage](docs/usage.md) of CPU, memory, disk and network for dens and nodes, with history, and an [activity log](docs/activity.md) of each den
- [Screenshots and screen recording](docs/recording.md) of desktop dens, and input with [typing speed](docs/agents-mcp.md#typing-speed) and [mouse motion](docs/agents-mcp.md#mouse-motion) for agents
- Two runtimes: an existing Docker engine (`runc`, or `runsc` with **Add gVisor**), or the built-in gVisor runtime
- [Updates](docs/updates.md) from the UI, signed and checked, with **Upgrade all** for every node and relay host that you may upgrade
- Relay with teams, roles (owner, manager, member, viewer), groups, tags and permission rules
- CLI for every action, with `--json`, and an MCP server over stdio or streamable HTTP
- Desktop app for macOS, Windows and Linux, with **Start at login** and a notch view on macOS

## Screenshots

| Dens on this machine and on the nodes of your team | A new den, or a den from an archive |
|---|---|
| <img alt="The Dens page: desktop and shell dens on three nodes, with state, runtime, resources and usage" src="docs/images/dens.png"> | <img alt="The New den dialog: runner, kind, image, runtime, isolation and resources" src="docs/images/create-den.png"> |
| **Nodes**: your machines, their runtimes and their usage | **Team secrets**: env variables, files and TOTP codes in dens |
| <img alt="The Nodes page: this machine and two Linux nodes of a relay team" src="docs/images/nodes.png"> | <img alt="The Secrets page: five team secrets with tags, expiry and permissions" src="docs/images/secrets.png"> |

## Install

**Installer script** (the `knoll` CLI and server, no admin rights):

```sh
# macOS and Linux: installs to ~/.local/bin
curl -fsSL https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh | sh
```

```powershell
# Windows PowerShell: installs to %LOCALAPPDATA%\Knoll\bin and adds it to your user PATH
irm https://github.com/mburakdonmez/knoll/releases/latest/download/install.ps1 | iex
```

The script downloads the archive for your OS and CPU and stops when its SHA-256 does not match `SHA256SUMS` of the release. `SHA256SUMS` lists the scripts too, and `SHA256SUMS.sig` signs it. To read a script before it runs, download it, read it, then run it: `curl -fsSLO https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh`, then `sh install.sh`. Options, such as `--bin-dir` or `--service`, are in the [CLI reference](docs/cli.md#install).

**Other ways:**

| What | How |
|---|---|
| Homebrew (macOS, Linux) | `brew trust mburakdonmez/knoll` once (Homebrew asks you to trust third-party taps), then `brew install --formula mburakdonmez/knoll/knoll` (the CLI) or `brew install --cask mburakdonmez/knoll/knoll` (the desktop app, macOS) |
| Desktop app | From the [latest release](https://github.com/mburakdonmez/knoll/releases/latest): `.dmg` (macOS), `-setup.exe` (Windows), `.deb` or `.AppImage` (Linux) |
| Docker | `ghcr.io/mburakdonmez/knoll`, for a relay or a node in a container: see [Self-hosting](docs/self-hosting.md) |
| From source | Go 1.26 or later and [Bun](https://bun.sh): `make build` writes `bin/knoll`, `make desktop` writes the desktop app |

The desktop app runs Knoll and puts the `knoll` command on your PATH. The apps are not code-signed yet. On macOS, if Gatekeeper blocks Knoll, run `xattr -dr com.apple.quarantine /Applications/Knoll.app`. On Windows, SmartScreen can show a warning: select **More info**, then **Run anyway**.

## Quick start

<!-- dist-readme:start -->

### 1. Start Knoll and make a den

```sh
knoll serve                       # the UI and API on http://127.0.0.1:7777
knoll ui --open                   # in a second terminal: open the UI
knoll node prepare --runtime builtin   # or --runtime docker: the runtime and the den images
knoll den create --kind desktop --name demo
knoll den exec demo -- uname -a
knoll den screenshot demo -o demo.png
```

`knoll node prepare` sets up the runtime and downloads the den images, with progress. The UI does the same steps: the first-run flow prepares the node, and **New den** on the Dens page creates a den on the node you choose.

### 2. Connect an AI agent

To set up the agents on this machine in one step: `knoll agents install --all`, or **Settings** → **AI agents** in the app. For another MCP client, add `knoll mcp`:

```json
{
  "mcpServers": {
    "knoll": { "command": "knoll", "args": ["mcp"] }
  }
}
```

See [docs/agents-mcp.md](docs/agents-mcp.md) for the skills, the tool list and HTTP mode.
<!-- dist-readme:end -->

### 3. Reach your nodes from anywhere

Run a relay on a server with Docker Compose:

```sh
docker compose -f deploy/compose/relay.yml up -d
```

Then sign in from each node and link it to your team:

```sh
knoll login --relay https://relay.example.com
knoll link add
```

**Add a node** on the relay page gives one command that installs, links and starts Knoll on a new machine. See [docs/relay.md](docs/relay.md) and [docs/self-hosting.md](docs/self-hosting.md).

## Documentation

| Page | Content |
|---|---|
| [Getting started](docs/getting-started.md) | Install, first den, first relay |
| [Concepts](docs/concepts.md) | Dens, nodes, runtimes, relays, teams, profiles, links |
| [CLI reference](docs/cli.md) | Every command, and the installer options |
| [Agents and MCP](docs/agents-mcp.md) | Agent setup, skills, MCP tools |
| [Desktop app](docs/desktop-app.md) | The app, the notch view, start at login |
| [Runtimes](docs/runtimes.md) | Docker or built-in, gVisor, advice per OS |
| [Ports](docs/ports.md) and [Routes](docs/routes.md) | Port forwarding, proxy URLs, relay routes and ports |
| [Secrets](docs/secrets.md) | Team secrets and TOTP |
| [Usage](docs/usage.md), [Activity](docs/activity.md), [Recording](docs/recording.md) | Metrics, the activity log, screenshots and recordings |
| [Teams and permissions](docs/teams-and-permissions.md), [Authentication](docs/authentication.md) | Roles, rules, tags, login forms, API tokens |
| [Relay](docs/relay.md), [Self-hosting](docs/self-hosting.md) | Run a relay, Docker Compose, HTTPS, Tailscale |
| [Updates](docs/updates.md) | Update modes, remote upgrades, Upgrade all |
| [Security](docs/security.md) | Threat model, the root helper |
| [Development](docs/development.md), [Architecture](docs/ARCHITECTURE.md), [Releasing](docs/releasing.md) | Build, tests, code contracts, the release workflow |

Releases are built and signed by the GitHub Actions workflow `release`. Before a release publishes, the installer scripts install the new CLI on Linux, macOS and Windows runners. See [Releasing](docs/releasing.md).

## License

Knoll is licensed under the [Apache License 2.0](LICENSE). If you redistribute Knoll or a work based on it, also commercially, keep the `LICENSE`, [`NOTICE`](NOTICE) and [`THIRD_PARTY_LICENSES`](THIRD_PARTY_LICENSES) files with it.

Knoll comes with absolutely no warranty. [`THIRD_PARTY_LICENSES`](THIRD_PARTY_LICENSES) and [`NOTICE`](NOTICE) cover the third-party software in the programs, and each image has `/usr/share/doc/knoll-sources.txt`. See [Licenses](docs/licenses.md).

## Contributing

Issues are welcome. We do not accept pull requests from outside yet. See [CONTRIBUTING.md](CONTRIBUTING.md). Report security problems as [SECURITY.md](SECURITY.md) tells you, not in a public issue. This project uses the [Contributor Covenant](CODE_OF_CONDUCT.md).
