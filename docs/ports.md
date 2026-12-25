# Ports

Use a port of a den from another place: your machine, another den, a browser, or the internet. You do not restart the den: you enable and disable ports while it runs.

## Target and entrances

A **forward** has one **target** and one or more **entrances**:

- The target is one port of one den: node, den, port and protocol (`tcp` or `udp`), for example `dev:8000/tcp`.
- An entrance is one place that accepts traffic for the target. Each entrance has a kind.

Each entrance runs, and is stored, where it listens: the hub of your machine, a node, or the relay. Knoll stores no forward object. A forward is the list of the entrances that share one target.

| Kind | Where it listens | Protocols | Who can use it | Needs |
|---|---|---|---|---|
| `machine` | A local port of your machine. The Knoll hub (the app or `knoll serve`) listens. | TCP, UDP | Programs on your machine. With bind `0.0.0.0`, also your network. | `forward` on the den. The hub on your machine. |
| `den` | A port inside another den. The node listens. | TCP, UDP | Programs in the other den | `forward` on both dens. See [Den entrances](#den-entrances). |
| `route` | An HTTP route of the relay: `https://<route address>/f/<team>/<name>/` | HTTP, WebSocket | Who: `team`, `users`, `link` or `public` | `forward`, and `expose.team`, `expose.link` or `expose.public` for the Who. A routes host on the relay. See [Routes](routes.md). |
| `relay_port` | A TCP or UDP port of the relay: `tcp://<relay>:<port>` | TCP, UDP | Anyone on the internet (public). An IP allow list can limit it. | `forward` and `expose.port`. The operator turns the mode `port` on. See [Relay ports](#relay-ports). |
| `connect` | Your machine, with `knoll connect <team>/<name>` | TCP, UDP | Team members after login: `team` or `users` | `forward` and `expose.team`. Members need `connect`. See [Connect entrances](#connect-entrances). |

The UI, the CLI and agents (MCP) all use the same list (`GET /api/v1/entrances`), so each of them shows the entrances of the others.

## Quick start

In the den, start the app: `python3 -m http.server 8000`. Then use the UI or the CLI.

With the UI:

1. Open the den and select the **Ports** tab.
2. Select **Add**. Keep the tab **This machine**, and type `8000` as the port.
3. Select **Add and start**.
4. Open the address in the row, for example `http://127.0.0.1:8000`.

With the CLI:

1. Run `knoll den forward my-den 8000:18080`.
2. Open `http://127.0.0.1:18080`.
3. Press Ctrl-C to stop the forward and remove it.

An entrance enables the port on the node when it is not enabled.

## The Ports tab


To open the tab from the Dens page, click the ports badge of the den: the plug icon with the number of enabled TCP ports. The badge is a link to `/dens/<node>/<den>/ports`. On the web UI of a relay, you can also open the link in a new browser tab. The local UI gives access to one browser tab only, so there a new tab shows "Open Knoll from the desktop app".

The tab has two sections:

- **Ports of this den**: one group for each target port (`8000/tcp`). The rows of a group are its entrances.
- **Ports into other dens**: the den entrances that listen in this den. The UI gets them with `GET /api/v1/entrances?listen_den=<den id>`.

Each row shows:

- The kind, and the address: the local address, `<den>:<port>`, the route URL, the relay port, or the `knoll connect` command.
- The access of a relay entrance: `team`, `users`, `link` or **Public**.
- The state with its message, and **Retry**.
- The open connections, or the UDP flows, and the bytes in and out.
- **By**: UI, CLI or MCP.
- **Start** or **Stop**, **Edit** and **Remove**. **Remove** asks first when connections are open. **Edit** changes the access and the route options, and makes a new secret link.

Filters above the sections show only one kind or one protocol. A node port without an entrance shows the row "No entrance". Its proxy URLs still work: see [Proxy URLs](#proxy-urls). **Proxy URL only** in the Add dialog enables a port for proxy URLs only, and makes its [Relay link](#the-relay-link) when the relay has a routes host.

### The Add dialog


**Add** opens a dialog with one tab for each kind: **This machine**, **Another den**, **Route**, **Relay port** and **Connect**. A tab that is not available says why, for example:

- "The relay operator turned public access off"
- "You need the permission expose.public"

The **Route** tab has the route options. The **Advanced** section has the path rewrites and the headers. See [Routes](routes.md#options).

### Public entrances


A route with Who `public` and every relay port are public: anyone on the internet can open them. The row and the den header show a **Public** badge.

To make an entrance public, type the den name in the confirm dialog. The button is on only when the field is the den name. The request sends it as `confirm`. The CLI flag is `--yes-public <den name>`. An agent must ask the user first.

### Limited entrances

When a team limit stops traffic, the row shows **Limited** with the limit and the count, for example "Limited: requests". The marker stays for 60 seconds. See [Limits](#limits).

### Errors and their fix

| Error | Message | Fix |
|---|---|---|
| `port_in_use` | The port is in use. | Select **Use N**: N is a free port. |
| `missing_permission` | You may not do this (missing permission X). | Ask a team manager for the permission X. |
| `mode_off` | The relay operator turned the mode off. | Ask the relay operator to turn the mode on. |
| `range_full` | No free relay port. | Ask the relay operator for a larger range. |

### A relay UI

A UI that a relay serves has no local hub. Its **This machine** tab says "Needs the Knoll app or knoll serve on this machine". The other kinds work.

## Modes

| Mode | Where it lives | Ends when |
|---|---|---|
| Persistent | Saved in `$KNOLL_HOME/forwards.json`. The hub starts it again when the hub starts. | You remove it. **Stop** keeps it in the list. |
| Ephemeral | Only in the memory of the hub | You stop it, the hub stops, or its owner process ends (the CLI command, the MCP server). When the hub starts again, a `knoll den forward` that still runs makes its forward again: see [When the hub restarts](#when-the-hub-restarts). |
| Proxy URL only (UI) | The node port only, with no local listener | You disable or remove the port |

## States

| State | Meaning | What to do |
|---|---|---|
| listening | The local port accepts connections. | Connect to `<bind>:<local port>`. |
| stopped | No local listener. | **Start**. |
| waiting | The den is stopped or the node does not answer. The local port stays open, and the hub tries again every 3 seconds. | Start the den, or wait for the node. |
| disabled | Shown as "Disabled on the node". A disable on the node stopped the forward. | **Start** enables the port again. |
| error | The message tells why. | Fix the cause, then **Retry**. |

## CLI

```
knoll den forward <den> <port>[:<local port>][/udp]... [--bind 127.0.0.1] [--persist] [--node <node>]
knoll den forward <den> <port>[:<port in B>][/udp]... --into <den B> [--into-node <node>] [--bind 127.0.0.1] [--persist]
knoll den forwards [<den>] [--kind K] [--protocol tcp|udp] [--into <den B>]   # alias: fwd
knoll den expose <den> <port> (--route <name> | --relay-port <N|any> [--name <name>] | --connect <name>) [--persist]
knoll connect <team>/<name> [--local-port N] [--bind A]
knoll den forwards start|stop|rm <id or ref>
knoll den forwards edit <id> [--local-port N] [--bind A] [--mode persistent|ephemeral] [--idle-timeout D] [access and route flags]
knoll den ports <den>
knoll den ports enable <den> <port>[/udp] [--name <name>] [--http]
knoll den ports disable <den> <port>[/udp]
knoll den ports rm <den> <port>[/udp]
knoll den ports url <den> <port> [--via local|relay] [--keep-path] [--browser]
knoll admin entrances [set --modes M --routes-url U --relay-ports a-b --bandwidth MB --connections N --requests-per-min N]
knoll admin teams limits <team> [--bandwidth MB --connections N --requests-per-min N | --default]
```

- `forward` asks the local hub: the hub of `$KNOLL_HOME`, or a `--url` on loopback with the `forwards` feature.
- Without `--persist`, the forward is ephemeral and the CLI process owns it. The command prints state and connection changes. Ctrl-C removes the forward.
- When the forward stops elsewhere (UI, another command), the command exits with "no forwarded port is left".
- When the hub restarts, the command makes the forward again, or exits with an error. See [When the hub restarts](#when-the-hub-restarts).
- With `--persist`, the hub keeps the forward and the command returns at once.
- Without a local hub, `forward` listens in its own process and prints "No local Knoll hub runs: this command listens itself, and the Knoll UI does not show the forward." `--persist` then fails.
- `forwards` lists the entrances of all kinds, one line each. See [CLI: Ports](cli.md#ports) for the columns. An `<id>` can be a ref, an id or a unique prefix of an id. An id that is equal to one forward and starts the id of another one is not unique: use the ref. When two profiles use two URLs of one relay, a forward of that relay shows two times, and its id is not unique either: use the ref. An empty `<id>` is an error. When a node or a relay did not answer, a command with an id prints a warning that names the forward. Use the ref in scripts: it gives no warning.
- `ports` manages the node ports: which ports are enabled, their names and the **HTTP** mark.
- Add `/udp` to a port for UDP (see [UDP](#udp)). `ports` shows UDP ports as `53/udp`.
- `--into <den B>` opens the port inside den B, not on your machine. See [Den entrances](#den-entrances).
- `forwards --into <den B>` lists only the den entrances that listen in den B (**Ports into other dens** in the UI).
- `forwards edit` changes every field that Edit in the Ports tab changes. See [CLI: Ports](cli.md#ports).
- `ports url` enables the TCP port and marks it HTTP first, as the UI does. `--via local` makes the link through the local hub (**This machine**), `--via relay` through the relay of the node (**Relay**). On a relay with a routes host, `--via relay` makes the [Relay link](#the-relay-link). See [Proxy URLs](#proxy-urls).
- The table [UI, CLI and MCP](#ui-cli-and-mcp) maps each UI option to its CLI flag and MCP field.

### When the hub restarts

An ephemeral forward ends with the hub. `knoll den forward` without `--persist` continues to run and makes its forwards again:

1. When the hub does not answer, the command prints one line, for example "The Knoll hub at 127.0.0.1:7777 does not answer: connection refused. Trying again for 2 minutes."
2. It tries again after 1 second, then with longer waits of at most 5 seconds. For the hub of `$KNOLL_HOME`, it reads the address and the token again each time. A `--url` keeps its URL and token.
3. When the hub answers, the command makes each forward again with the same local port, bind address, protocol and idle time. A change that you made while the forward ran stays. It prints "Forwarding again 127.0.0.1:8000 -> dev:8000 (ephemeral, id ...)".

The command stops all its forwards and exits with an error in these cases:

- The hub, the relay or the node does not answer for 2 minutes.
- The hub refuses the token. Run the command again with the token of the hub.
- Another program uses the local port, or you have no permission.
- The den is gone, or its container is gone.
- The den is stopped. A node that just started can show a running den as stopped. So the command waits for 15 seconds. The 15 seconds start when the hub and the node answer again, or when the runtime of the den starts.
- Somebody disabled or removed the den port. Only the start of the command enables a port. A forward that comes back does not.

A forward that you stop or remove stays removed: the command makes a forward again only after a restart of the hub. A hub of Knoll 0.3.1 or older does not tell the command that it restarted. With such a hub, the command makes a forward again only when it saw that the hub did not answer. Else it exits with "no forwarded port is left".

The hub removes a den port that the command enabled when the command ends, also after a restart of the hub. See [When the hub removes a den port](#when-the-hub-removes-a-den-port).

`--into` has the same rules, with these differences:

- A den port that `--into` enabled stays enabled when the command ends.
- The node removes the entrance when the connection from the command to the node ends: the hub, the relay or the node restarts, or the network has a short cut. The command then makes the entrance again on the same port in den B. When the entrance is still on the node, the command holds it again.
- The node tells the command when somebody removes the entrance. The command does not make such an entrance again.
- The den that must run is den B. When den A is stopped, the entrance waits for it.
- For 15 seconds, a port in use in den B is not an error: the old listener can still end.

## Rules

- Only enabled ports forward. The node keeps the list of each den. It survives a node restart and is gone when the den is deleted.
- Without a local port, the hub takes the remote port when it is free, else the next free port (up to the remote port + 100).
- The default bind address is `127.0.0.1`. Use `0.0.0.0` only when other machines must connect.
- Before it listens, the hub connects to the address. A program that answers there makes the port "in use". On macOS a `127.0.0.1` listener can hide a program on `0.0.0.0`.
- A port in use gives a 409 with a free `suggested_port`.
- An ephemeral forward needs a running den. A persistent forward of a stopped den waits.
- The local port and the bind address change only while there is no listener.
- **Remove** deletes a node port that the forward enabled, when no other entrance uses it. See [When the hub removes a den port](#when-the-hub-removes-a-den-port).
- Disable closes the open connections of that port at once. Stop closes all connections of the den.
- A port marked **HTTP** also serves proxy URLs. Turn HTTP off to close those connections.
- Connections without traffic close after 1 hour (`knoll serve --port-idle-timeout 30m`, env `KNOLL_PORT_IDLE_TIMEOUT`, `off` for never).
- Permissions: a list of ports needs `view` on the den. Enable, disable and forwards need `forward`. Proxy URLs need `use`. `use` also gives `forward`, unless a rule denies `forward`. A viewer gets 403.

### When the hub removes a den port

A machine forward adds its port to the den when the den does not have it. The hub removes such a port when the last entrance to it ends: a machine forward, a den entrance or a relay entrance. A stopped entrance in the list still uses the port.

The hub removes only ports that a machine forward added. A port that `knoll den forward --into` or `knoll den expose` enabled stays enabled. To remove it, use `knoll den ports rm <den> <port>`.

- At the end of the last machine forward, the hub removes the port at once. When a node or a relay is slow, the command does not wait for it, and the port goes some seconds later.
- When another entrance is the last one, the hub removes the port some seconds after you end that entrance on this machine. When it ends in another way, the hub removes the port in less than one minute.
- When a node or a relay that can have an entrance to the port does not answer, the port stays. The hub looks again every 45 seconds. For a den of a relay team, this includes each offline node of the team.
- When no profile on this machine can ask the relay team of a den for its entrances, the port stays. Examples are a session that ended, or a relay on this machine that is off. Sign in to the relay with `knoll login`, start the relay, or remove the port.
- When no other entrance uses the port, the end of the last machine forward does not wait for open connections. The hub removes the port and closes them, also the connections of another machine.
- When the hub removes the port later, for example after a restart of the hub, it first waits until the open connections of the port close.
- After a restart of the hub, the port waits for a `knoll den forward` that still runs, for at most 4 minutes. When the command ends, the hub removes the port. A port of a forward from the UI does not wait. The same wait applies after a network cut to a command with `--into`.

A port that you enabled stays. When you enable a port again on this machine (UI, CLI or MCP), give it a name, or change its **HTTP** mark, it is your port, and the hub does not remove it. Disable alone does not change this.

Limits: the hub does not see the machine forwards of another machine, or the entrances that you may not view. It can remove a port that only such an entrance uses. To keep the port, give it a name: `knoll den ports enable <den> <port> --name <name>`. The hub sees a name from each machine, but not a second enable from another machine.

## Relay routes

To share an HTTP app with other people, use a relay route: `knoll den expose <den> <port> --route <name>`. The relay serves it at `https://<route address>/f/<team>/<name>/`, also when your machine is off. See [Routes](routes.md).

## Relay ports

A relay port is a TCP or UDP port of the relay that leads to a port of a den: `knoll den expose <den> <port> --relay-port any --yes-public <den name>`. The relay serves it, also when your machine is off.

- The operator sets the range with `--relay-ports 20000-20099` (env `KNOLL_RELAY_PORTS`), and turns the mode `port` on in `PATCH /api/v1/admin/entrances`. The range must be published and open in the firewall (see [Self-hosting](self-hosting.md)).
- Give a port of the range, or `any` for the lowest free one. A port outside the range gets 400. A taken port gets 409 `port_in_use` with a free port. A full range gets 409 `range_full`.
- A relay port is **public**: raw TCP and UDP have no place for a login or a link. The access settings are an IP allow list (`--allow-ip`) and an expiry (`--expires`). At the expiry the relay closes the port. For team members only, use a connect entrance.
- It needs `forward` and `expose.port` on the den. The creator of a den does not have `expose.port`: it needs a rule, or an owner or manager.
- Each new connection or flow checks the creator again. The relay opens the den port as the creator.
- Idle: 1 hour for TCP, 60 s for a UDP flow, or `idle_timeout_sec`.

## Connect entrances

A connect entrance lets team members open a den port on their own machine, after login, with no open port on the relay:

```sh
knoll den expose db 5432 --connect db --persist   # the owner
knoll connect acme/db                                # a team member: 127.0.0.1:5432
```

- `knoll connect` needs a sign-in to the relay (a profile), not a local hub. Each TCP connection or UDP flow is one WebSocket to `/api/v1/teams/{team}/entrances/{name}/connect`.
- Who is `team` (every member) or `users` (named users and groups). A member also needs `connect` on the den. Whoever may view the den has `connect`, unless a rule denies it.
- The creator needs `forward` and `expose.team` on the den. The mode `connect` is on by default.

## When a relay entrance ends

`knoll den expose` without `--persist` keeps its route, relay port or connect entrance while it runs. Ctrl-C removes the entrance, and the exit code is 0. The command exits with code 1 and an error in these cases:

- The entrance is gone: somebody removed it, or its den, node, team or creator. The relay must be newer than 0.3.2. With an older relay, the command continues to run.
- The connection to the relay ended: the hub or the relay stopped, or the network had a cut. The command does not make the entrance again. The relay keeps a persistent entrance. It removes an ephemeral entrance when it sees the end of the connection, which can take some time after a network cut. Look at `knoll den forwards` before you run the command again: while the entrance exists, its name is taken.

When you make the entrance persistent while the command runs, the command continues to run. The relay then keeps the entrance after the command ends, also after Ctrl-C.

## Limits

The relay operator limits the `public` and `link` entrances of each team (routes and relay ports). Team entrances and connect entrances have no limits.

| Limit | Effect when over |
|---|---|
| `bandwidth_bps` | Bytes per second of all those entrances of the team, both ways. Copies wait. |
| `connections` | TCP connections, UDP flows, HTTP requests in flight and WebSockets of the team. A new one is refused: TCP closes, UDP drops, HTTP gets 429. |
| `requests_per_min` | HTTP requests of the team per minute. HTTP gets 429 with `Retry-After`. |

`0` is no limit (the default). The operator sets the relay default in `PATCH /api/v1/admin/entrances` (`limits`), and a team override in `PATCH /api/v1/admin/teams/{team}` (`entrance_limits`, `null` clears it). An entrance shows `limit` (`kind`, `at`, `count`) for 60 s after a limit stopped its traffic. The counters live in the relay process.

## Proxy URLs

A proxy URL opens a web app of a den in a browser, with no local port and no entrance. Use **This machine** or **Relay** next to **Proxy URL** in the group row of the port, `knoll den ports url`, or the MCP tool `open_port_url`. HTTP and WebSocket only. Raw TCP (a database, SSH) needs an entrance.

### The Relay link

When the relay has a routes URL, **Relay** makes a link on an address of its own (a host or a port of the route, see [Addresses](routes.md#addresses)):

```
https://<route address>/f/<team>/<den>-<port>/
```

The app answers there as at its root page. You need nothing in the app.

1. Start the app in the den, for example on `127.0.0.1:3000`.
2. In the Ports tab, click **Relay** next to **Proxy URL** of the port. **Proxy URL only** in the Add dialog does the same in one step.
3. Copy or open the link.

The link is a [route](routes.md) with these defaults:

| Option | Default | What it does |
|---|---|---|
| **Keep the path** | off | Off: the app gets `/x` for `/f/<team>/<name>/x`. On: the app gets the full path. Set it before the click, or in **Edit** of the route. |
| **Find absolute paths** | on | `/assets/app.js`, `fetch('/api/x')`, `<form action="/login">` and a WebSocket to `/ws` of the app page reach the app. See [Absolute paths](routes.md#absolute-paths). |
| **Rewrite redirects** | on | `Location: /login` becomes `/f/<team>/<name>/login`. |
| **Rewrite cookie paths** | on | `Path=/` becomes `Path=/f/<team>/<name>`. |
| Access | secret link | Anyone with the link. The link opens a session and leaves the address. |
| Expiry | a day without use | Each request moves the end forward (`access.idle_expiry_sec` 86400). A stopped link starts again with the next click. |

The route shows as a row under the port, with **Edit**, **Stop** and **Remove**. A new click on **Relay** gives the same route a new link, and the old link stops. The click needs `forward` and `expose.link` on the den, and the operator mode `link`. API: `POST /api/v1/entrances` with `"kind": "route"` and `"quick": true`.

`knoll den ports url <den> <port> --via relay` and the MCP tool `open_port_url` with `via: "relay"` send the same request, with `created_by` `cli` or `mcp`. `--keep-path` (MCP `keep_path: true`) turns on **Keep the path**. The CLI prints the link on stdout and the route ref on stderr. The MCP answer has `url` and `route`. Without `--via`, a CLI or MCP server that talks to a relay makes the same link.

Without a routes URL, with one shared routes origin on a relay with more than one team, or without these permissions, **Relay** makes the `/p/<token>/` link below on the relay address, and the Ports tab says why. The CLI prints the reason on stderr, and MCP in `note`. The CLI and MCP also use the `/p/` link when the relay answers 400 (a relay before quick routes). The relay operator can set a routes host ([Self-hosting](self-hosting.md#routes-host)).

### Port tokens


`POST /api/v1/port-urls` gives a proxy URL with a random token. The endpoint does not enable the port. The UI, `knoll den ports url` and the MCP tool `open_port_url` first enable the TCP port and mark it HTTP (`PUT /api/v1/nodes/{ref}/dens/{id}/ports/{port}` with `enabled` and `http`), then ask for the link. A UDP port gets no proxy URL. The token is the only credential: keep the link private. It expires after a day without requests, and after a restart of the hub or relay. Each request checks the permissions of the user who made the link again.

**This machine** (`--via local`, `via: "local"`) asks the local hub. **Relay** (`--via relay`, `via: "relay"`) asks the relay of the node. On a local hub, that request goes through the profile of the node: `POST /api/v1/profiles/{profile}/relay/api/v1/port-urls` with the header `X-Knoll-Team`. Without `--via`, the hub or relay that the command talks to makes the link.

| Where | `url` | `browser_url` |
|---|---|---|
| Local hub | `http://127.0.0.1:7777/p/<token>/` | `http://p<port>-<token>.localhost:7777/`: an origin of its own, the app at `/` |
| Relay | `https://relay.example.com/p/<token>/` | the same as `url` |

Under `/p/<token>/` the app gets the header `X-Forwarded-Prefix: /p/<token>` and runs in a CSP sandbox (no cookies, no storage, an opaque origin). The proxy changes no paths, no redirects and no HTML. An app that uses absolute paths (`/assets/app.js`), cookies or redirects works only at `/`: use the `browser_url` of a local hub, the [Relay link](#the-relay-link) on a routes host, or a forward. WebSockets of the app work in both forms.

## How the node reaches a port

The node does not publish ports when it creates a den. For each connection it runs a small relay process inside the den through the engine's exec API, and that process connects to `127.0.0.1:<port>` (then `::1`). So:

- it works on every engine: Docker on Linux, Docker Desktop, and the built-in runtime (Lima VM on macOS, WSL2 on Windows, the Linux service). The engine API is the only path it needs, also when the engine runs in a VM,
- it works under gVisor (`runsc`) and `runc`,
- apps that listen only on `127.0.0.1` work too.

The relay program is the first one the image has: `perl` (every Debian and Ubuntu image), `python3`, `socat`, `nc` or `bash`. An image with none of them answers 409.

A relay process waits for its own child processes before it ends, also when the node stops it. So a den whose PID 1 does not reap orphans (an image that runs `sleep` or an app as PID 1, without an init) keeps no zombie processes from forwards, UDP flows and den entrances.

For a local node, the hub pipes each connection in its own process. For a node of a relay, the hub opens a tunnel to the relay with the session of the profile.

## UDP

Add `/udp` to forward a UDP port: `knoll den forward dns 53:5353/udp` sends the datagrams of `127.0.0.1:5353` to port 53 of the den. In the Ports tab, select **UDP** in the add row.

- UDP 53 and TCP 53 are two ports. Disable or remove one, and the other stays.
- The relay program in the den is `perl` or `python3`. Other programs cannot keep the datagrams apart. A den without both gives 409 `no_udp_relay` "den X has no perl or python3: UDP needs one of them".
- The program sends to `127.0.0.1:<port>`. After the first refusal (ICMP port unreachable) it changes one time to `::1`.
- Each source address on your machine is one **flow**: one relay process in the den. Replies go back to that source. The UI and `knoll den forwards` count flows, not connections.
- A flow closes after 60 seconds without datagrams (`idle_timeout_sec` of the forward, 1 to 86400). **Edit** changes it, also while the forward runs: the forward listens again on the same port, and open flows end.
- A datagram has at most 65507 bytes. While a new flow starts (about one exec start), up to 64 datagrams wait. More are dropped.
- UDP ports have no proxy URL and cannot be HTTP.
- `GET /listening?protocol=all` adds the bound UDP sockets. Without it, the list stays TCP only.

## Den entrances

A den entrance opens a port of den A inside den B. A program in B connects to `127.0.0.1:<port>` in B and reaches the port of A. Use it, for example, to give the app in one den the database of another den.

1. Run `knoll den forward db 5432 --into app`.
2. In den `app`, connect to `127.0.0.1:5432`.
3. Press Ctrl-C to stop the entrance and remove it.

With `--persist` the node keeps the entrance, also after a restart of the node. Stop it with `knoll den forwards stop <ref>`. The ref of a den entrance is `n:<listen node>:<id>`. `knoll den forwards` shows the entrance as `<den B>:<port>` in the ADDRESS column.

The node runs the entrance, not your machine. Your machine can sleep, and a persistent entrance continues to work.

### Same node and other node

| Where A and B are | Path of the data | Needs |
|---|---|---|
| Same node | The node only. The data does not leave the node. | Nothing more |
| Two nodes | Node of B, then the relay, then node of A | Two nodes of the same relay team |

A node of a relay and the local node of your machine are two nodes for this rule. Other pairs give 400 "a den entrance across nodes needs two nodes of the same relay team".

### Programs in the dens

- Den B needs `perl` or `python3`. The node starts a listener program in B with one of them. Every Debian and Ubuntu image has `perl`.
- Den A needs the same relay program as a forward: see [How the node reaches a port](#how-the-node-reaches-a-port). UDP needs `perl` or `python3` in A too.

### How a connection gets to A

1. The listener in B runs as root and makes the folder `/run/knoll-lsn/<entrance id>` with mode 0700. When `/run` is not writable, it uses `/tmp/knoll-lsn-<entrance id>`.
2. For each TCP connection, the listener makes a unix socket in that folder with mode 0600.
3. The node connects to that socket through a second exec within 30 seconds. Then the listener deletes the socket.
4. The node connects the socket to the port of A.

Each connection has its own exec stream, so a slow connection does not stop the others. Only root in B can open the folder: another user in B cannot take a connection. A loopback TCP port for this step would let any process in B take it.

For UDP, the listener in B uses one exec stream for all flows of the entrance. Each source address in B is one flow, as for a UDP forward.

### Rules of den entrances

- To make an entrance, you need `forward` on den B and on den A. A list needs `view`.
- Before it makes the entrance, the hub enables the port of A with its protocol, as a forward does.
- Without a port in B, the node takes the port of A when it is free in B, else the next free port (up to the port + 100). A port in use gives 409 `port_in_use` with a free `suggested_port`.
- The default address in B is `127.0.0.1`.
- The entrance runs while B runs. When B stops, the state is **waiting**. When B starts again, the entrance listens again.
- When the listener in B stops while B runs, the node starts it again after 3 seconds.
- An ephemeral entrance made with `hold` ends when its hold WebSocket closes. When no hold opens, it ends 30 seconds after the create. The CLI and MCP hold it until they end. The node closes the hold with status 1000 when the entrance ends. The hold goes through the local hub (and the relay), so it also ends when one of them stops: see [When the hub restarts](#when-the-hub-restarts).
- A TCP connection closes after the idle time of the node (1 hour). A UDP flow closes after 60 seconds without datagrams. `idle_timeout_sec` changes both, 1 to 86400.

### The permission check

The relay grants each entrance that goes through it: an entrance between two nodes, and an entrance that you make through the relay on one node. Every 15 seconds the node asks the relay if the creator of each such entrance can still forward ports of A.

- When the relay says no, the entrance stops. Its state is **error**, with a message such as "ann@example.com may no longer forward ports of den db (missing permission forward)".
- When the relay does not answer, the entrance continues to run, as dens do.
- An entrance between two nodes needs the relay for each new connection. The relay checks the grant and the permission each time.

## Measurements

### TCP

Measured on Linux (WSL2, Docker 29, 64 MiB HTTP download):

| Path | runc | gVisor |
|---|---|---|
| Node API tunnel | 307 MB/s down, 164 MB/s up | 117 MB/s down, 108 MB/s up |
| `knoll den forward` through the local hub | 113–130 MB/s | 54–63 MB/s |
| `knoll den forward` through a relay | 33–45 MB/s | 21–36 MB/s |

Local forwards on the same host, gVisor, with `python3 -m http.server` in the den and the relay on loopback. Each cell is 9 downloads of 64 MiB in 3 runs:

| Path | Local forward | `den forward` |
|---|---|---|
| Local node | 57–77 MB/s | 44–70 MB/s |
| Through a relay | 33–49 MB/s | 23–56 MB/s |
| Proxy URL through the relay, no local port | 22–60 MB/s | — |

Through a relay the two paths cost the same: no run had a clear winner. On a local node the hub opens the port in its own process, without a WebSocket.

A new connection takes about 120–150 ms (exec start). A round trip on an open connection takes about 1 ms.

### UDP

Measured on Linux (WSL2, Docker 29) with `internal/forward/testdata/udpbench`: an echo in the den, 10 seconds of 1200-byte datagrams at the highest send rate (about 23,000 to 42,000 each second), and 1000 round trips of 32 bytes. Each cell is perl / python3:

| Path | Echoes each second, runc | Echoes each second, gVisor | Round trip p50, runc | Round trip p50, gVisor |
|---|---|---|---|---|
| Local node | 23,102 / 27,799 | 3,014 / 2,537 | 1.6 / 1.4 ms | 1.5 / 1.7 ms |
| Through a relay | 17,599 / 14,391 | 3,228 / 2,499 | 1.8 / 1.9 ms | 2.0 / 3.0 ms |

The other datagrams of the send burst are lost: UDP has no flow control. A new flow takes 100 to 250 ms before its first echo (one exec start).

## API

See the Node API and the Hub API in [ARCHITECTURE.md](ARCHITECTURE.md#ports).

## UI, CLI and MCP

Each option of the Ports tab and of the Entrances settings of a relay, with its CLI flag and MCP field.

|UI|CLI|MCP|
|---|---|---|
|Ports of this den: node ports, listening ports|`knoll den ports <den>`|`list_ports`|
|Kind and protocol filters|`den forwards [<den>] --kind K --protocol P`|`list_forwards` `kind`, `protocol`|
|Ports into other dens|`den forwards --into <den>`|`list_forwards` `listen_den`, `listen_node`|
|Enable a port, name, HTTP mark|`den ports enable <den> <port>[/udp] [--name N] [--http]`|`enable_port` `name`, `http`|
|Disable a port|`den ports disable`|`disable_port`|
|Remove a port (×)|`den ports rm`|`remove_port`|
|Proxy URL: This machine / Relay|`den ports url <den> <port> [--via local\|relay] [--keep-path] [--browser]`|`open_port_url` `via`, `keep_path`|
|Proxy URL only (Add dialog)|`den ports enable <den> <port> --http`|`enable_port` `http: true`|
|Add: This machine (port, protocol, local port, bind, mode)|`den forward <den> <port>[:<local>][/udp] [--bind A] [--persist]`|`forward_port` `local_port`, `protocol`, `bind`, `persistent`|
|Add: Another den, both directions (port, its port, bind)|`den forward <den> <port>[:<port in B>][/udp] --into <B> [--into-node N] [--bind A]`|`create_entrance` kind `den`, `listen_den`, `listen_port`, `bind`|
|Add: Route (name, access, route options, Advanced)|`den expose <den> <port> --route <name>` with `--who`, `--user`, `--group`, `--allow-ip`, `--expires`, `--idle-expiry`, `--keep-path`, `--no-path-fallback`, `--add-prefix`, `--rewrite`, `--host-header`, `--origin`, `--origin-sni`, `--tls-verify`, `--req-header`, `--resp-header`, `--no-redirect-rewrite`, `--no-cookie-rewrite`, `--connect-timeout`, `--idle-timeout`, `--no-websocket`|`create_entrance` kind `route`, `who`, `users`, `groups`, `allow_ips`, `expires_at`, `idle_expiry_sec`, `route` (`strip_prefix`, `path_fallback`, ...)|
|Add: Relay port (number or any, name, allow list, expiry)|`den expose ... --relay-port <N\|any> [--name N] [--allow-ip] [--expires] [--protocol udp]`|`create_entrance` kind `relay_port`, `relay_port`, `name`, `idle_timeout_sec`|
|Add: Connect (name, team or users, expiry)|`den expose ... --connect <name> [--who users --user --group] [--expires]`|`create_entrance` kind `connect`|
|Confirm for public|`--yes-public <den name>`|`confirm`|
|Use N (port_in_use)|The error names the command with the free port|The error names the call with the free port|
|Start, Retry|`den forwards start <id>`|`start_forward`|
|Stop|`den forwards stop <id>`|`stop_forward`|
|Remove|`den forwards rm <id>`|`remove_forward`|
|Edit: port, bind, mode, UDP idle timeout|`den forwards edit <id> --local-port --bind --mode --idle-timeout` (`--idle-timeout`: UDP machine entrances and den entrances)|`update_entrance` `port`, `bind`, `mode`, `idle_timeout_sec` (the same)|
|Edit: access, New link, route options|`den forwards edit <id>` with the flags of `expose`, `--new-link`, `--yes-public`|`update_entrance` `who`, `users`, `groups`, `allow_ips`, `expires_at`, `idle_expiry_sec`, `new_link`, `route`, `confirm`|
|Secret link, shown one time|Printed after `expose` and `forwards edit --new-link`|`access.link` in the answer|
|Row: access, IP list, expiry, Limited, state, traffic, by|`den forwards` columns ACCESS and STATE; `--json`|`list_forwards`|
|Entrances settings: modes, routes URL, relay port range, default limits|`knoll admin entrances [set --modes --routes-url --relay-ports --bandwidth --connections --requests-per-min]`|`get_entrance_settings`, `update_entrance_settings`|
|Team entrance limits|`knoll admin teams limits <team> [--bandwidth --connections --requests-per-min \| --default]`; `admin teams` column LIMITS|`set_team_entrance_limits`, `get_entrance_settings` `teams`|

The UI asks before Stop or Remove closes open connections. The CLI and MCP act at once.
