# Security

This page gives a summary of the threat model of Knoll: what it protects, how, and where its limits are. To report a security problem, see [SECURITY.md](../SECURITY.md).

## What Knoll protects

| Asset | Protection |
|---|---|
| The host of a node | Dens run in containers, with gVisor when the runtime has it |
| The local UI and API | They listen on `127.0.0.1` only and need the local token |
| Relay accounts | Passwords as bcrypt hashes, tokens as SHA-256 hashes, rate limits on login |
| The dens of a team | Roles and rules, checked by the relay on every call |
| The dens of one link | A node shows them only through that link |
| The secrets of a team | Envelope encryption (AES-256-GCM) under a master key in the OS key store, a systemd credential or a passphrase file. Rules checked by the relay. Values only in a memory file system of the den. See [Secrets](secrets.md#threat-model). |

## Isolation of dens

- With `runsc` (gVisor), a process in a den talks to the gVisor application kernel, not to the host kernel. This is the recommended isolation for code that you do not trust, for example code from an AI agent.
- With `runc`, a den is a normal container. It shares the kernel of the host, or of the Docker VM.
- `auto` (the default) picks `runsc` when the runtime has it. The UI shows the isolation of each node and den.
- Inside a den, the user `knoll` has passwordless `sudo`. Treat a den as fully controlled by whoever uses it.

The built-in runtime adds its own limits:

| OS | Limits |
|---|---|
| macOS | A separate Linux VM. No folders of the Mac are mounted in it. Only TCP ports 41000 to 48999 are forwarded to the Mac. |
| Linux | A separate Docker Engine as a root service, with its own socket (group `knoll`), bridge, nftables table and data folder. The service runs only root-owned copies of its binaries, never files that a user can change. |
| Windows | A separate WSL2 distribution with no Windows drive mounts and no Windows interop. Its Docker engine needs mutual TLS on `127.0.0.1`. |

Knoll checks the checksum of each file that the built-in runtime downloads.

WARNING: Do not give Knoll the Docker socket of a host that you cannot lose. Access to a Docker socket gives root access to its host. In the "Host Docker" setup of [Self-hosting](self-hosting.md#host-docker), a person who controls Knoll can control the host. A process that escapes from a `runc` den can also control the host.

## Display (VNC)

- Each desktop den has its own random VNC password. The runner publishes the VNC port on `127.0.0.1` only.
- Browsers reach the display through the Knoll API, which needs a token. The MCP tools never show the VNC password.
- A user with `view` can also hear the den ([Sound](audio.md)). The node takes only acks from a listener, and nothing of them goes to the den. The node checks each sound frame from the den before it sends it. The sound server of the den listens only on a unix socket in the den.
- The node gets the sound, and sends the microphone, over TCP port 14713 of the den, which the runner publishes on `127.0.0.1` only. Other dens on the same Docker network and programs on the computer of the node can connect to it, as to the VNC port. They get nothing without a key of 32 random bytes. Each start of the program has a new key, which stays in memory and never goes over the network. The connection has no encryption, as for VNC.
- A user with `use` can turn on the own microphone for a den. Then every person who may use this den and every program in it can record it. The microphone starts only with a click of the user in that window. The node, another user or a program in the den cannot start it. It never starts again by itself. It stops when the window closes, when a window of the desktop app hides (not when it is minimized), and when the UI sees that the right is gone. A browser window that you hide does not stop it. The people who only listen do not hear it, unless a program in the den plays it. The node checks the type, the size and the rate of each message of a microphone before the den gets it.
- A user with `view` but not `use` gets a view-only display. The relay drops the keyboard, mouse and clipboard messages of that user after the VNC handshake.

## Local hub

- The local listener is `127.0.0.1:7777` by default.
- When the desktop app uses a `knoll serve` that already runs, the app opens a second listener for its window: `127.0.0.1` with the port of the server + 1, or a free port. Its own endpoints (windows, dialogs, clipboard) need the local token in the `Authorization` header. It passes all other requests to the server, which checks the token. It never adds a token. It refuses each request whose `Host` is not its own address.
- In the windows of the desktop app, only the pages of the local hub get the microphone. It also gives the names of the [sound devices](desktop-app.md#sound-devices). On Windows, WebView2 asks the user. No page gets the camera.
- Every API call needs the local token: 32 random bytes in `~/.knoll/local-token` (mode 0600).
- The UI reads the token one time from the URL fragment (`#token=`), which the browser does not send to the server. Then the UI keeps it in session storage.
- The API accepts `?token=` only on WebSocket upgrades, because a browser cannot set headers on a WebSocket.

## Relay

- Passwords: bcrypt (cost 12).
- Sessions, API tokens, node tokens, login tokens, invites and pairing codes: random, and stored as SHA-256 hashes.
- Login and signup have a rate limit for each client IP address. The relay reads `X-Forwarded-For`, `X-Forwarded-Host` and `X-Forwarded-Proto` only from the proxies in `--trusted-proxy`. Without that flag, it ignores these headers.
- A relay without an address listens on `127.0.0.1:7780` and saves this address. Knoll keeps an address that is saved already. If you did not choose it, see [Run a relay](relay.md#run-a-relay). The account that becomes the operator of a new relay needs the one-time owner setup code that only the machine of the relay shows (`relay-setup-code`, mode 0600): the first account, or with `--owner-email` and no email verification the account with that email. So a stranger who reaches a new relay first cannot become its operator. See [The first account](relay.md#the-first-account-the-owner-setup-code).
- Links in emails (sign-in, email confirmation, invites) use only `--public-url`, never the `Host` of the request. A relay with SMTP does not start without `--public-url`.
- With SMTP, new users must confirm their email by default. The first email sign-in of an account with an unconfirmed email removes its password, its sessions, its API tokens and its one-time tokens. So a person who signed up first with the email of another person loses access when the owner of the email signs in.
- The email-link form always gives the same answer, so nobody can use it to learn which emails have accounts.
- A node authenticates its tunnel with the node token of one link. The relay sets the user and the team of each call (`X-Knoll-User`, `X-Knoll-Team`) and removes any copy from the client. The node takes the den scope from the link, never from a header.
- A node sends its node token to a new relay URL (`knoll link set-url`) only after the server there proves that it is the same relay. Both sides prove with an HMAC that they know the token, over the team, the node, a random nonce and the URL. The token and its hash do not leave the node. The relay gives this proof only for its `--public-url` and for loopback URLs without a path. It never reads the URL from the `Host` header. So a server that forwards the check to the real relay does not get a proof for its own URL. Only the local hub can change the URL: a relay user cannot. See [Relay identity check](ARCHITECTURE.md#relay-identity-check).
- A loopback URL can be an SSH tunnel, a local proxy, or a port of a den that `knoll forward` opened. The relay cannot see where it ends. Give a loopback URL only when you trust the program that listens there.
- The relay checks roles and rules before it sends a call to a node.
- Only the user who registered a node in a team, or a holder of its current node token, can register the same node id again. Another manager of the team gets HTTP 409.
- The UI pages send `Content-Security-Policy: frame-ancestors 'none'` and `X-Frame-Options: DENY`. No other site can show the UI in a frame, for example to trick a user into approving a device login.

### Routes

Routes of den apps ([Routes](routes.md)) never use the origin of the relay UI. The relay UI keeps its session in the storage of its own origin. An app on that origin could read the session of every visitor and use their account.

A cookie `Path` gives no isolation between apps on one origin (RFC 6265, section 8.5): the page of one app can read another app with the cookies of the visitor. So each route gets its own origin: a host for each route (`--routes-url https://*.apps.example.com`) or a port for each route (`--routes-url https://host:28100-28149`). The route session cookie has no `Domain`, so only the address of its route gets it. Browsers do not keep cookies apart by port. On a port, the relay keeps all cookies of the app under the path of the route, gives the session cookie a name for each route, refuses service workers, and clears the storage of a port when a new route gets it. On a wildcard host, a new route with the name of a deleted route clears the storage and the service workers of the old app on its first page. The relay removes its cookies and the secret of a link before the request goes to the app. The relay keeps only a SHA-256 hash of each secret link.

The hosts of a wildcard and the ports of a range are one site, so `SameSite` cookies do not keep routes apart. The relay refuses a request to a route from the page of another route (`Sec-Fetch-Site: same-site`): fetch, form POST and WebSocket. Only a navigation with `GET` or `HEAD` may come from another site, so links between apps work. A route with a sign-in (Who team, users or link) also refuses requests of other sites, and, from a browser without `Sec-Fetch-Site`, a WebSocket or POST whose `Origin` is another origin. A public route takes requests of other sites. The response header changes of a route go through the same cookie filter as the app: they cannot set a relay cookie or a cookie with `Domain`. For more isolation, give the routes a domain of its own that no other site uses, or one on the [Public Suffix List](https://publicsuffix.org/).

A routes URL with one shared origin (`https://apps.example.com`) runs routes only while the relay has one team. There, the apps of the team can read each other with the cookies of the visitor, and the relay refuses service workers.

The relay checks the creator of a route on every request. A route stops when the creator loses `forward` or the `expose` action of the route, or leaves the team. A public route needs the typed den name, and the operator turns public routes on.

### Limit: the relay sees relayed traffic

Today, the relay ends the HTTPS connection and sends the call through the tunnel of the node. The relay process can see the traffic that it relays: the display, terminal input and output, files and command output. There is no end-to-end encryption between your browser and the node.

So use a relay that you run yourself, or a relay whose operator you trust. On one machine without a relay, no traffic leaves the machine.

### Which node a command uses

A node of a team tells the relay which dens it has, with their ids, names and errors. Knoll checks the format of the den ids and den names before a command uses a den. These rules select the den, the node and the team, and show the text:

- Knoll uses only dens whose id and name have the format that Knoll makes. The relay, the hub, the CLI and the MCP tools check this.
- If Knoll finds a den id or name on two nodes, the command stops and lists the nodes.
- If Knoll finds more than one team id for a slug or a name in `--team`, the command stops and lists the teams. `--profile` limits the search to one profile.
- In the commands for nodes and dens, with `knoll serve`, a `--team` value in the form of a team id is only an id.
- When a node or a relay did not answer, a command that deletes, sends data or opens the network does not go on with a den name alone. For data and the network, a den on this computer gives a warning instead. See [How Knoll finds a den or a node](cli.md#how-knoll-finds-a-den-or-a-node).
- The local hub shows a node of a relay as this computer only while a link of this computer with the same team id is connected, or when the relay runs in the same process.
- When a den, node or team is not clear, the message shows the names of others in quotes and cuts long names.
- The CLI prints control characters in text of others as escapes. See [Text from other machines](cli.md#text-from-other-machines).
- In a command that Knoll proposes, the names, ids and refs of others have only plain characters.

If a den of this computer shows without its team, make sure that the link is connected (`knoll link ls`), and use the same relay URL in the profile and in the link. If the two URLs must be different, use the `--public-url` of the relay in the profile. On the computer that runs the relay, use the `--public-url`, or a loopback address (`localhost`, `127.0.0.1`) with the port of the relay.

#### Use Knoll safely

- In scripts, use `--node <ref>` with the full ref from `knoll node ls`, together with the den id.
- Use `--profile` with `--team` when you have profiles on several relays.
- Add only nodes whose owners you trust to a team, and sign in only to relays that you trust. The owner of a node sees and controls the dens on it: the files, the input, the secrets and the results of your commands.
- Read a command from a message before you run it.
- Update the CLI, `knoll serve` and the relay together, and restart `knoll serve`.

## Activity log

- The node logs the actions in each den ([activity](activity.md)). The relay sets the user, the email, the API token name, the source IP and a request id of each call. The client and agent names come from the client, and nobody checks them.
- **Detailed mode stores typed text**, also passwords that someone types in the den. It is off by default. Only `manage` on the den can turn it on, read detailed entries or delete the log. Each mode change is in the log.
- The log never holds secret values, file contents, command output or the clipboard text (unless **Include clipboard text** is on).
- Hash chains show a changed entry, a removed entry and an unrecorded removal. Someone with write access to `activity.db` can write a new chain. Keep exports, or note the head hash, to find that.
- `activity.db` is in `$KNOLL_HOME` with the other node state. Keep it private.

## Network and privacy

- **No telemetry.** Knoll sends no usage data and no crash reports.
- **No default relay.** No Knoll code has a built-in relay address. Knoll contacts a relay only when you give its URL.
- **Relays are separate.** A relay never calls another Knoll server. Its only outbound calls go to SMTP and Stripe, and only when the operator sets them.
- **HTTPS.** The CLI and the hub refuse an `http://` relay URL that is not on a loopback address, unless you set `--insecure-relay`.
- **Installers.** `install.sh` and `install.ps1` stop when the SHA-256 of the archive does not match `SHA256SUMS`. A relay serves the release files of its version only after it checks `SHA256SUMS` with the release key and each file with `SHA256SUMS`. It serves only the files that `SHA256SUMS` names. The images release `images-<image version>` has its own `SHA256SUMS`, signed with the same key, and a node checks it the same way.

## The root helper

Knoll runs as your user. A few steps need root: an update of a binary that only root may write (`/usr/local/bin/knoll` of `install.sh --system`, the `.deb`), the restart of a system service that runs Knoll, the system service of the built-in runtime on Linux, and the gVisor steps of a Docker Engine on Linux. For these steps, Knoll uses the root helper: a small service that runs as root and does only a closed list of operations. You set it up one time. After that, Knoll never asks for a password.

| System | Service | Socket | Config |
|---|---|---|---|
| Linux | `knoll-root.service` (systemd, root) | `/run/knoll-root.sock` | `/etc/knoll/root.json` |
| macOS | LaunchDaemon `com.mburakdonmez.knoll.root` | `/var/run/knoll-root.sock` | `/etc/knoll/root.json` |
| Windows | service `KnollRoot` (LocalSystem) | named pipe `\\.\pipe\knoll-root` | `%ProgramData%\Knoll\root.json` |

The helper binary is a root-owned copy of `knoll` (`/usr/local/lib/knoll/knoll-root`, `/Library/PrivilegedHelperTools/com.mburakdonmez.knoll.root`, `%ProgramFiles%\Knoll\knoll-root.exe`), started as `knoll root-helper serve`.

**Setup.** The first install sets it up: `install.sh --system` or `install.sh --root-helper` (sudo asks one time; the default `install.sh` uses no admin rights and leaves the helper for later), the `.deb` (its postinst, for the user of `sudo` or `pkexec`), the first start of the desktop app (one administrator, polkit or UAC dialog), and the Windows installer (one UAC dialog). An existing install without the helper sets it up at the next update that needs root: **Update now** or `knoll update` asks for the password one time. A remote upgrade that needs root answers `manual_update` with `root_setup: true`, and the dialog offers **Set up root access** (`POST /api/v1/root-helper/setup`, node feature `root_helper`). The password dialog then opens on the desktop of that machine, and the person at that machine answers it. Without a desktop session, the answer says why, and `knoll root-helper setup` in a terminal of that machine does the same. When sudo works without a password, the setup asks nothing. Check the state with `knoll root-helper status`.

**Operations.** The helper refuses every other request:

| Operation | What it does | Checks |
|---|---|---|
| `binary.install` | Puts the `knoll` of a release archive at a path of `binaries` in the config | The signature of `SHA256SUMS` with the release key built into the helper, the SHA-256 of the archive, the release mark of the binary, not older than the installed one |
| `binary.backup`, `binary.restore`, `binary.drop-backup` | Keep, put back or remove `<path>.knoll-backup` | Only a path of `binaries` |
| `helper.update` | Replaces the helper binary, then restarts it through its service manager | The same checks as `binary.install` |
| `deb.install` (Linux) | `dpkg -i` of a `knoll_<v>_<arch>.deb` | The signature and the checksum, the package `knoll`, newer than the installed one |
| `service.restart` | Restarts a system unit (Linux) or a `com.mburakdonmez.knoll.*` LaunchDaemon (macOS) | A unit of `units` in the config, or one whose `ExecStart` runs a path of `binaries`. Never the helper itself |
| `engine.setup`, `engine.systemctl`, `engine.remove`, `engine.config`, `engine.reload` (Linux) | The system service of the built-in runtime | A `knoll-*` name. The Docker and gVisor archives must have the checksums built into Knoll. `systemctl` takes `start`, `stop` or `restart` only. `daemon.json` may only get the `runsc` arguments of this Knoll |
| `engine.gvisor-swap`, `engine.gvisor-rollback`, `engine.gvisor-prune` (Linux) | Change the gVisor release of the built-in runtime: place the new release and point `bin/runsc` to it, point it back to the old release, or delete the releases but one | An installed `knoll-*` engine and gVisor release names only. A swap takes only the gVisor release that this Knoll pins, and its archive must have the built-in checksum |
| `docker.config-read`, `docker.config-set`, `docker.restart`, `gvisor.install`, `gvisor.prune` (Linux) | The gVisor steps of a Docker Engine | Only the `--config-file` and the unit of a running `dockerd` of a system unit. A config change may add or remove only a `runsc` runtime in `/usr/local/lib/knoll/gvisor/`. The gVisor archive must have its built-in checksum |

Each request and its result go to the log of the helper (the journal, or `/var/log/knoll-root.log` on macOS) with the uid of the caller.

**Why it is safe.**

1. **Who may call.** The kernel tells the helper who connected: `SO_PEERCRED` on Linux, `LOCAL_PEERCRED` on macOS, the token of the pipe client on Windows. Only the users in the config (root-owned, not writable by others) and root may call. On Windows, the ACL of the pipe also lets only these users open it. The socket has mode 0666: a user that a setup adds to a group keeps the old groups until the next login, and the setup must work at once. The uid check does the authentication.

   On Windows, the setup creates `%ProgramData%\Knoll` and `root.json` with their admin-only ACL in one step. The setup refuses an existing `%ProgramData%\Knoll` that is a symbolic link or junction, that SYSTEM or Administrators do not own, or that another account may write. The helper refuses a `root.json` with such an owner or ACL. Remove the folder and run the setup again.
2. **What it runs.** A closed list of operations with typed arguments. An unknown operation or an unknown argument is refused. The helper runs no shell command that a caller gives, and starts no program from a path that a caller gives.
3. **Which files it trusts.** None of the caller. It copies a release file (not a link, owned by the caller or root) into a root-owned folder, and checks only the copy with the keys built into the helper. A changed file after the check has no effect.
4. **Where it writes.** Only at the paths of its config, the fixed paths of the built-in runtime and gVisor, and its own binary.
5. **No network.** The helper has no network listener. It reaches nothing outside the machine.

Residual risk: a user of the config can install any genuine Knoll release that is not older than the installed one, and can restart Knoll services. That user can also do this with a password. A process that runs as that user has the same access. This is also true for the Docker socket that the user already has.

To remove the helper: `sudo knoll root-helper uninstall` (the `.deb` removes it with the package). On Windows, run the same command as an administrator.

## Den archives

A den archive (`knoll den export`, **Export…** on the den page) is not signed. Import checks that each part matches the manifest of the same file, and refuses unsafe entries, but it cannot tell who made the file. The new den runs the programs of the archive. Import only archives from people that you trust. An archive holds all of `/home/knoll` and the environment variables of the den: keep it private. See [Den archives are trusted input](cli.md#den-archives-are-trusted-input).

## MCP over HTTP

`knoll mcp --http` gives control of your dens to every client that reaches it. Set `--http-token` (or `KNOLL_MCP_TOKEN`) when the address is not `127.0.0.1`. Knoll prints a warning when the address is reachable from other machines and has no token. The endpoint also refuses cross-origin browser requests.

## Known limits

### Team members can choose runc and any image, and dens reach your network

These limits are accepted for the first public release. A fix is planned.

- A team member who may create dens on your node can choose the `runc` isolation and any image. A process that escapes from a `runc` den controls the host of the node.
- A den can reach the local network of the node and the cloud metadata address `169.254.169.254`. On a cloud VM, a den can read the instance metadata, and with it the credentials of the VM role when the VM has one.

So add only people that you trust to the teams that use your nodes. On a cloud VM, give the VM no role, or block `169.254.169.254` and your LAN for the containers in a firewall of the host.

Planned fix: a setting of the node owner that allows `runc` for remote users (off by default), and no access from dens to the LAN and the metadata address by default.

## Your part

- Use gVisor (`runsc`) for code that you do not trust.
- Run your own relay, behind HTTPS (see [Self-hosting](self-hosting.md)).
- Give agents and CI an API token for one team, with an expiry date.
- Give people the smallest role that they need, and use rules to limit members.
- Keep `~/.knoll` private. It holds the local token, your sessions and the node tokens.
