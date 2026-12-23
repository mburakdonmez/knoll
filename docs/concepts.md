# Concepts

Knoll has a small set of parts. This page names each part and shows how the parts connect. The [Architecture](ARCHITECTURE.md) page gives the exact contracts.

## Den

A den is one isolated Linux environment. It is a container with one of two kinds:

| Kind | What you get |
|---|---|
| `desktop` | Ubuntu 24.04 with an XFCE desktop, a VNC server, Firefox ESR or Chromium, and input tools (`xdotool`, `scrot`, `xclip`). You see and control it in the browser. |
| `shell` | Ubuntu 24.04 with `bash`, `curl`, `git`, `python3` and `sudo`. No display. |

In each den, the user is `knoll` (uid 1000, passwordless `sudo`) with the home `/home/knoll`. A stop keeps the files. A remove deletes them.

A den made with **Delete when stopped** (`knoll den create --rm`) is temporary: it exists only while it runs. Any stop deletes it with its files: Stop, the end of its main program, a stop by the runtime or the computer, a failed creation, or a restart that does not start the den again. A restart that works keeps it. See [Temporary dens](cli.md#temporary-dens).

A den name has 1 to 40 characters from `a-z`, `0-9` and `-`, and is unique on its node. Without a name, Knoll makes one like `brave-otter`. A den can also use another container image (`--image`). Such an image works as kind `shell`, or as kind `desktop` only when it obeys the desktop image contract in [Architecture](ARCHITECTURE.md#den-images).

## Node

A node is a machine that runs `knoll serve` with the runner on. The runner creates, starts, stops and removes the dens of the node. A laptop, a workstation, a server and a WSL2 distribution can each be a node.

Each node has a stable id (in `~/.knoll/node-id`) and a name (the host name by default).

## Runtime

A runtime is where the dens of a node run. The UI says "runtime". The code says "engine".

| Runtime | What it is |
|---|---|
| `docker` | A Docker engine that already runs on the machine: Docker Desktop, Docker Engine, OrbStack, Colima or Rancher Desktop |
| `builtin` | A runtime with gVisor that Knoll installs and runs itself. No Docker needed. |

Inside a runtime, each den uses an OCI runtime: `runc` (normal containers) or `runsc` (gVisor, an application kernel). `auto` picks `runsc` when the runtime has it. See [Runtimes](runtimes.md).

## Local hub and UI

`knoll serve` opens a local listener on `127.0.0.1:7777`. It serves the web UI and the API that the CLI, the MCP server and the desktop app use. Every request needs the local token from `~/.knoll/local-token`.

The local hub shows the local node and also the nodes of every team in every profile. So one window shows all your nodes.

## Relay

A relay is a server that connects people to nodes from anywhere. Any `knoll serve --relay-host` is a relay. A relay keeps users, teams, rules and tokens in its own database. Nodes open a tunnel to the relay, so a node needs no open ports. See [Relay](relay.md).

Knoll has no built-in relay address. You choose the relay.

## Team

A team lives on one relay. It has members, nodes, groups and permission rules. Each member has one role: owner, manager, member or viewer. A user can be in many teams. See [Teams and permissions](teams-and-permissions.md).

## Profile

A profile is one saved sign-in: a relay URL, an account and its session. The CLI, `knoll mcp`, the local hub and the desktop app read the same profiles from `~/.knoll/profiles.json`. You can have many profiles, for many relays or many accounts on one relay. See [Authentication](authentication.md).

## Link

A link connects one node to one team on one relay. A node can have many links, to many teams on many relays.

A den created through a link is visible only through that link, and on the local hub. So two teams that share a node do not see the dens of each other. The UI calls the links of a machine **Shared with**: open **Settings** → **This machine**.


## Dens page

The **Dens** page lists every den you can see in one table: the dens of this machine and of every node of every team of every profile. Filter by name, node, team, state, kind or tag, and group by node or team. A node that does not answer shows as an **Unreachable** row. A den with enabled TCP ports shows a badge with a plug icon and their number. Click the badge to open the [Ports tab](ports.md#the-ports-tab) of the den. **New den** asks first for the runner: the node that runs the den. When the image of the den is missing on that node, the dialog offers **Download** and **Build locally**. A user without `manage` on the node sees who can prepare it.


## How the parts connect

```mermaid
flowchart LR
  subgraph Node["Your machine (node)"]
    R[runner] --> RT["runtime (Docker or built-in)"]
    RT --> B1[den]
    RT --> B2[den]
    H["local hub 127.0.0.1:7777"] --> R
  end
  App["desktop app / browser"] --> H
  CLI["knoll CLI / knoll mcp"] --> H
  Node -- "tunnel (one per link)" --> Relay["relay (knoll serve --relay-host)"]
  Team["team members in a browser"] --> Relay
```

Where a CLI command goes:

1. `--url` and `--token`, when you give them.
2. A running local `knoll serve`. It sees all your nodes.
3. The relay of the selected profile, directly.
