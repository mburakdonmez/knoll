# Knoll documentation

Knoll runs isolated Linux environments, called dens, on your machines, for people and AI agents. These pages tell you how to install it, use it and run it for a team.

## Start here

| Page | Content |
|---|---|
| [Getting started](getting-started.md) | Install Knoll, prepare a node, create your first den, link a node to a relay |
| [Concepts](concepts.md) | Dens, nodes, runtimes, relays, teams, profiles and links |

## Use Knoll

| Page | Content |
|---|---|
| [Desktop app](desktop-app.md) | The app for macOS, Windows and Linux, the notch view, the `knoll` command on the PATH |
| [Sound](audio.md) | Hear a desktop den, use your microphone in it, select the devices, dens from older images |
| [Updates](updates.md) | Auto, Ask or Off, channels, how each install updates, `knoll update`, signed releases |
| [Runtimes](runtimes.md) | Docker or the built-in runtime, gVisor, advice for each OS |
| [Agents and MCP](agents-mcp.md) | The MCP tools, client configuration, the CLI for agents |
| [Usage](usage.md) | CPU, memory, disk and network of dens and nodes, and the history |
| [Activity](activity.md) | The activity log of each den: who did what, detailed mode, retention, tamper evidence |
| [CLI reference](cli.md) | Every `knoll` command |

## Teams and relays

| Page | Content |
|---|---|
| [Relay](relay.md) | What a relay does, how nodes connect, how relays stay separate |
| [Teams and permissions](teams-and-permissions.md) | Roles, member defaults, rules, groups, tags, view-only access |
| [Secrets](secrets.md) | Team secrets: permissions, use in dens, encryption, master key stores, backups, threat model |
| [Authentication](authentication.md) | Login forms, profiles, API tokens, browser confirmation |
| [Plans and billing](plans-and-billing.md) | Plan limits, seat math, Stripe setup for operators |
| [Self-hosting](self-hosting.md) | Docker Compose deploys: relay only, all-in-one, host Docker |

## Reference

| Page | Content |
|---|---|
| [Security](security.md) | Threat model summary |
| [Development](development.md) | Repository layout, build, tests, the mock UI |
| [Releasing](releasing.md) | Build and publish a release, the release files, the Homebrew tap, signing |
| [Architecture](ARCHITECTURE.md) | APIs and contracts between the parts of the code |
| [Licenses](licenses.md) | The license of Knoll in plain words, the third-party software in each artifact, the source code offer |

Screenshots in these pages come from the UI with its mock API: `cd ui && bun run screenshots` writes them again (see [Screenshots](development.md#screenshots)).
