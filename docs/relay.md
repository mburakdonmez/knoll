# Relay

A relay connects people to nodes from anywhere. Without a relay, Knoll works on one machine: the UI, CLI and MCP server reach only the local node. With a relay, your team uses the nodes of the team from any browser, CLI or agent.

The relay is part of the `knoll` binary. There is no separate server program.

## What a relay does

- It keeps accounts, teams, members, groups, rules, invites, sessions, API tokens, node registrations and billing state in its own SQLite database, `relay.db`.
- It serves the same web UI as the local hub. People sign in in a browser.
- It accepts a tunnel from each linked node, and sends API calls of the team through that tunnel.
- It checks the role and the rules of the caller on every call before it sends the call to a node.
- It keeps the tags and the creator of each den for each team.
- It keeps the [secrets](secrets.md) of each team, encrypted, and gives a node the values of a den at its start.

## Run a relay

| How | Command |
|---|---|
| On a server, with Docker Compose | `docker compose -f deploy/compose/relay.yml up -d` (see [Self-hosting](self-hosting.md)) |
| On any machine | `knoll serve --relay-host` |
| Relay only, no dens | `knoll serve --relay-host --no-runner` |
| In the desktop app | **Settings**, **Run a relay in this process** |

A relay listens on `127.0.0.1:7780` by default (`--relay-listen`): only this machine can connect. Its first start saves this address as `relay_listen` in `config.json`, and each later start uses it. To let other machines connect, set `--relay-listen 0.0.0.0:7780`, or put a reverse proxy in front. The compose files and the server image set `0.0.0.0:7780` inside the container. The local hub stays on `127.0.0.1:7777`.

After an update from Knoll 0.3.2 or older, a relay without an address listens on `127.0.0.1:7780`, and the log has one warning. The relay ports and the routes ports use the same host, so they close too. If other machines cannot connect any more, set `--relay-listen`, `KNOLL_RELAY_LISTEN` or `relay_listen` in `config.json` to `0.0.0.0:7780` on the machine of the relay, and start Knoll again. When you use the relay from another machine, do this before the update: an upgrade from there cannot repair it. A return to Knoll 0.3.2 does not open the relay again, because the address is saved.

Knoll keeps an address that is in `config.json` already. If `relay_listen` there does not start with `127.0.0.1`, for example `[::]:7780` or `0.0.0.0:7780`, the relay is open to other machines. If you did not choose this address, stop Knoll, set it to `127.0.0.1:7780`, and start Knoll again. For `[::]:7780`, the log has a warning at each start of the relay. To keep the relay open without the warning, set `0.0.0.0:7780`.

Set `--public-url` (or `KNOLL_PUBLIC_URL`) to the address that people use. Knoll puts it in the links of emails, invites and the browser confirmation. Links in emails use only this URL, never the address of the request, so a relay with SMTP must have it: without it, the relay does not start.

Behind a reverse proxy, set `--trusted-proxy` (or `KNOLL_TRUSTED_PROXY`) to the address of the proxy, for example `127.0.0.1`. You can give IP addresses and CIDRs, separated by commas. The relay reads `X-Forwarded-For`, `X-Forwarded-Host` and `X-Forwarded-Proto` only from these addresses. Without it, the relay ignores these headers: rate limits, IP allowlists and the activity log then see the address of the proxy.

### Run the relay in the desktop app

On a Mac, the desktop app can do the job of the launchd service of `install.sh --service`: one app with a tray icon that starts at login. The app uses the same `~/.knoll`, so the relay, the users, the nodes, the dens and the secrets stay the same.

Before you start:

- Install Knoll.app with the version of the service. **Settings**, **Updates** of the app and `knoll --version` show the versions.
- Log in to the desktop of the Mac as the user of the service.

Then move the server:

1. Quit Knoll if it is open: menu bar icon, **Quit Knoll**.
2. Run `knoll move-server --to app`. The command shows its question one time. The relay and the node are away for some seconds, and running jobs stop.
3. When the command says that macOS waits for your permission, allow Knoll in **System Settings**, **General**, **Login Items**.
4. Check the result: `knoll node ls` shows the nodes online, `knoll admin secrets status` shows the health `ok`, and **Settings**, **Start at login** is on.

What the command does:

- It writes the flags and variables of the service into `config.json` (see [Options in config.json](#options-in-configjson)) and turns **Start at login** on. When an option has no key, for example `--smtp-url`, the command names it and changes nothing.
- It renames the file of the service, `~/Library/LaunchAgents/com.mburakdonmez.knoll.serve.plist`, to `….plist.off`, and stops the service.
- It opens the app and waits until the server and the relay answer. When this fails, it starts the service again.

While the service is installed, the app waits for it and uses its server. When launchd does not have the service, the app runs the server itself only when `config.json` has the options of the service. Else the window names the options and tells how to start the service. When you remove the service, quit Knoll and open it again: an open app does not start a server in its place. The log of the service is `~/Library/Logs/Knoll/serve.log`.

The way back is `knoll move-server --to service`. It needs the `.plist.off` file, and a `knoll` with the version of the app. When the `knoll` of the service is older, run `knoll update --version <version>` with the version of the app. For a `knoll` from Homebrew, run `brew upgrade knoll`. When it is newer, update the app. The separate `knoll` of `install.sh` stays on the disk after the move, and it does not update with the app. An older version cannot open the `relay.db` of a newer one.

When you run `knoll move-server --to app` again and the service is off, the options of the service replace the ones in `config.json`. The command names the ones that differ before its question.

The options of the service win again after the way back. The command names the ones that you changed in the app. The keys stay in `config.json`.

The relay operator updates the app with **Upgrade relay** on the **Relays** page, or with `knoll relay upgrade`. The app asks before you quit it, and it starts again after a crash. See [Desktop app](desktop-app.md#run-a-relay-in-the-app).

### The first account: the owner setup code

A new relay has no owner. The account that becomes the relay operator needs the **owner setup code**. This stops a stranger who reaches the relay first from taking it.

- Without `--owner-email`: the first account needs the code and becomes the operator. Nobody can sign up before, whatever the `--signup` mode.
- With `--owner-email` and without email verification (no SMTP): the account with the owner email needs the code, also with an invite. Other accounts follow the `--signup` mode and need no code. Without the code, a stranger could sign up with the owner email first, because the relay does not check the email.
- With `--owner-email` and email verification: no code. The owner proves the email with the link in the email.

The relay writes the code to `relay-setup-code` in `$KNOLL_HOME` (mode 0600). It keeps the same code across restarts. You find it:

- In the output of `knoll serve --relay-host`, after "Owner setup code".
- In the desktop app, under **Host a relay here** (Onboarding) or **Host a relay** (Settings).
- In the file: `cat ~/.knoll/relay-setup-code`, or `docker compose exec knoll cat /data/relay-setup-code`.

Give the code in the **Owner setup code** field of the sign-up form, or with `knoll login --relay <url> --email <you> --signup --setup-code <code>`. After the owner account, the relay deletes the file, and the code does not work again. A relay that already has its operator needs no code.

When a relay host also runs dens, its own node joins the team of the relay operator (`--owner-email`, else the first user). `knoll link ls` does not list this team. On that machine, `knoll den create` and `knoll den import` ask if the den goes into this team or is local: see [Import into a team or as a local den](cli.md#import-into-a-team-or-as-a-local-den). In the UI of that machine, **New den** tells when the den is local, and how to make it in this team.

Important options of a relay:

| Flag | Default | Meaning |
|---|---|---|
| `--signup` | `open` | `open`: anyone can sign up. `invite`: only with an invite link. `closed`: invites work only for existing users. The operator can change the mode while the relay runs, see [Manage the relay](#manage-the-relay). |
| `--owner-email` | the first user | The relay operator. Can always sign up, manages the relay on its details page and with `knoll admin`. |
| `--plans` | `off` | `off`: every team is unlimited, and no page or command shows plans, seats or limits. `on`: plan limits, for a hosted relay. See [Plans and billing](plans-and-billing.md). |
| `--smtp-url`, `--smtp-from` | none | Email for invites, email links and email confirmation. Needs `--public-url`. |
| `--require-email-verification` | on with SMTP | New users must open a link in an email before they can use teams and nodes. `false` turns it off. |
| `--trusted-proxy` | none | Reverse proxies whose `X-Forwarded-*` headers count: IP addresses or CIDRs, separated by commas |
| `--secrets-store` | `auto` | Where the master key of the [secrets](secrets.md#where-the-master-key-lives) lives: `auto`, `keychain`, `dpapi`, `secret-service`, `systemd-creds`, `file`, `file:plain`, `off`. A store that the operator chooses on the relay details page replaces it. |
| `--secrets-passphrase-file` | none | The passphrase file of the `file` store. Without it, the operator types the passphrase in the UI, and secrets stay locked after each restart until an operator unlocks them. |
| `--secrets-versions` | `10` | The versions that the relay keeps for each secret |

The [CLI reference](cli.md) and `knoll serve --help` list all flags.

### Options in config.json

The desktop app gets no flags. It reads the options from `config.json` in `$KNOLL_HOME` (default `~/.knoll`). `knoll serve` reads the same keys. A flag wins over the environment variable, which wins over the key.

| Flag | Environment | Key | Value of the key |
|---|---|---|---|
| `--relay-host` | `KNOLL_RELAY_HOST` | `relay_host` | `true` or `false` |
| `--listen` | `KNOLL_LISTEN` | `listen` | text |
| `--relay-listen` | `KNOLL_RELAY_LISTEN` | `relay_listen` | text |
| `--public-url` | `KNOLL_PUBLIC_URL` | `public_url` | text |
| `--trusted-proxy` | `KNOLL_TRUSTED_PROXY` | `trusted_proxy` | text |
| `--routes-url` | `KNOLL_ROUTES_URL` | `routes_url` | text |
| `--relay-ports` | `KNOLL_RELAY_PORTS` | `relay_ports` | text |
| `--signup` | `KNOLL_SIGNUP` | `signup` | `"open"`, `"invite"` or `"closed"` |
| `--owner-email` | `KNOLL_OWNER_EMAIL` | `owner_email` | text |
| `--plans` | `KNOLL_PLANS` | `plans` | `"on"` or `"off"` |
| `--builtin-engine` | `KNOLL_BUILTIN_ENGINE` | `builtin_engine` | `"on"` or `"off"` |
| `--no-runner` | `KNOLL_NO_RUNNER` | `no_runner` | `true` or `false` |
| `--insecure-relay` | `KNOLL_INSECURE_RELAY` | `insecure_relay` | `true` or `false` |
| `--secrets-store` | `KNOLL_SECRETS_STORE` | `secrets_store` | text |
| `--secrets-passphrase-file` | `KNOLL_SECRETS_PASSPHRASE_FILE` | `secrets_passphrase_file` | text |
| `--secrets-versions` | `KNOLL_SECRETS_VERSIONS` | `secrets_versions` | number |

These options have a key too: `--node-name` (`node_name`), `--runtime` (`runtime`), `--metrics` (`metrics`) and `--metrics-history-days` (`metrics_history_days`). The rest, for example SMTP, the plan limits and Stripe, has no key.

While the relay is on, **Settings**, **Host a relay** changes the listener, the public URL, the trusted proxy and the routes URL. **Save** starts the relay again, and nodes and people connect again after some seconds. It does not write the value of a flag or a variable that you did not change. For the other keys, quit Knoll, change the file, and start Knoll again.

## How a node joins a team

A node joins a team through a **link**. The node opens the tunnel to the relay (a WebSocket on `/api/v1/tunnel`), so the node needs no open ports and no public address.

Sign in on the node, then link it. You must be an owner or a manager of the team:

```sh
knoll login --relay https://relay.example.com
knoll link add                         # the current profile and its team
knoll link add --profile work --team build
```

Or use a pairing code. The node then needs no account:

1. On a signed-in machine, run `knoll pair`. Or select **Add a node** on the Nodes page of the relay UI, or on the **Nodes** tab of the relay page (see [Add a node](#add-a-node)). The code is valid for 15 minutes and works one time.
2. On the node, run the printed command:

   ```sh
   knoll link add --relay https://relay.example.com --code ABCD-EFGH
   ```

### Add a node

**Relays** → **Details** → **Nodes** → **Add a node** gives one command that installs Knoll on a new machine, links it to a team, and runs it at boot or login:

1. **Team**: the teams where you are an owner or a manager. The operator sees every team.
2. **Platform**: Linux, macOS or Windows, and **Server/CLI**, **Desktop app** or **Homebrew**.
3. **Commands**: Knoll makes a pairing code for the team (15 minutes, one use) and shows the commands with a copy button. **New code** makes another code. The dialog waits for the new node and shows **Connected** with a link to its node page.

On Linux and macOS the command is:

```sh
curl -fsSL https://relay.example.com/install.sh | sh -s -- \
  --base https://relay.example.com/releases --relay https://relay.example.com --pair ABCD-EFGH --service
```

On Windows, in PowerShell:

```powershell
& ([scriptblock]::Create((irm https://relay.example.com/install.ps1))) -Base https://relay.example.com/releases -Relay https://relay.example.com -Pair ABCD-EFGH -Service
```

The installer options are in the [CLI reference](cli.md#install). The desktop app has no command: download it from the dialog, open it, then link it in **Settings** → **This machine** → **Share this machine with a team** → **Pairing code**.

The relay serves the files of its own version only. A new machine can download a release from GitHub, but the relay can also download the release for the machine. This helps a machine that cannot reach GitHub, or that reaches the GitHub limit for requests without a token:

- The relay reads the release with its update token (`update_token` in `config.json` of the relay host, or `KNOLL_RELEASE_TOKEN`), or from `KNOLL_UPDATE_BASE`. The new machine needs no token.
- The relay checks `SHA256SUMS` with the Knoll release key, and each file with `SHA256SUMS`, before it serves it. The installer checks the archive with `SHA256SUMS` again.
- The relay also serves the images release of its version, `/releases/download/images-<image version>/`, with the same checks. A node with `KNOLL_UPDATE_BASE=<relay>/releases` prepares its den images from it.
- The relay keeps a file in `release-cache/v<version>` or `release-cache/images-<image version>` in its home folder after the first download. It removes the files of older versions. Each file is downloaded one time. The relay disk holds the files that machines asked for, and the relay sends each file to each new machine.
- A development build of the relay serves no release files. Without a token, the dialog shows the reason, and the commands download from GitHub.

Without `--base`, the scripts download from GitHub.

Manage the links of a node:

```sh
knoll link ls
knoll link set-url 3f9c2a1b7d4e https://relay.example.com   # the relay has a new URL: the dens stay
knoll link rm 3f9c2a1b7d4e     # the node leaves that team, the dens of the link are deleted
```

CAUTION: `knoll link rm` deletes all dens of the link, with all files in them. You cannot undo this. The command shows the number of dens and asks first. To change only the URL of the relay, use `knoll link set-url`.

In the local UI, **Settings** → **This machine** → **Shared with** shows the same list, with the state of each tunnel. **Share this machine with a team** adds a link, with a profile and team or with a pairing code. **Change URL** does the same as `knoll link set-url`. **Remove** shows the number of dens that it deletes.

Only a removal deletes the dens of a link. When `config.json` loses a link, Knoll keeps its dens. `knoll link ls` and **Shared with** show them, with the ways to move or delete them. See [Dens without a link](cli.md#dens-without-a-link).

When `knoll serve` runs, link changes apply at once. Else the next `knoll serve` connects the links.

### Move a relay to a new URL

1. On the relay, make the new URL work, and keep the old URL if you can. The relay needs Knoll v0.3.2 or newer.
2. Set `--public-url` (or `KNOLL_PUBLIC_URL`) of the relay to the new URL, and restart the relay.
3. On each node, find the links of this relay with `knoll link ls`. Each link of the relay needs its own set-url. For each one, run `knoll link set-url <link id> <new URL>`, or select **Change URL** in **Settings** → **This machine** → **Shared with**.
4. On each machine with a profile of this relay, sign in again with the same profile name: `knoll login --relay <new URL> --name <profile>`. `knoll profile ls` shows the names. `set-url` does not change profiles.

CAUTION: Do not remove the old profile before you moved all its links. `knoll profile rm`, `knoll logout` and **Remove** on the Profiles page also remove the links that belong to the profile, and delete their dens. They show these links and the number of dens first. A moved link does not belong to a profile with another URL any more, so it stays. A sign-in with the same name replaces the profile and keeps all links.

Do not link the node to the same team again at the old URL. With a profile, `knoll link add` and **Share this machine with a team** refuse this. A pairing code cannot refuse it: it makes a second link, and the moved link cannot connect any more. To repair the moved link, sign in at the new URL and run `knoll link add` with that profile.

The node keeps its place in the team, its node token and its dens. With a running `knoll serve`, the tunnel connects to the new URL at once.

Before the change, the node and the relay prove to each other that they know the node token, but they do not send it. If this check fails, nothing changes:

| Message | What to do |
|---|---|
| cannot reach the relay | Examine the URL, the DNS name, the certificate and the firewall. |
| does not answer now | The relay or its proxy starts, or has a problem. Try again in one minute. |
| does not know this link | The URL is another relay, or the relay removed this node. Use the URL of the relay of this link. |
| does not confirm that … is its URL | First make sure that the URL is correct and that you control this host, because another server can also cause this error. Only then do step 2. Or use the public URL that the relay has now. The relay confirms only its `--public-url` and loopback URLs without a path. |
| is a loopback URL with a path | Use the loopback URL without the path, or the public URL of the relay. |
| too old to prove | Upgrade the relay to Knoll v0.3.2 or newer. |
| sends a redirect | Give the final URL of the relay. |

## Many teams, many relays

One node can have many links: to many teams on one relay, and to teams on many relays. Each link has its own node token.

A den created through a link is visible only through that link, and on the local hub of the node. The node sets this scope from the link of the tunnel, never from a request header. So two teams that share a node do not see the dens of each other.

Your local hub shows the local node and the nodes of every team in every profile. Each node there has a ref like `work:t1a2:n3b4` (profile, team id, node id). Use the ref with `--node` when two nodes have the same name.

## Who sees where a node is shared

A node can be in many teams. The **Shared with** section of a node (node page → **Settings**) shows a different view to each person:

| Who | What the section shows |
|---|---|
| You, on the machine itself (local UI) | Every team and relay. You can add and remove teams. |
| The owner of the link: the person who shared the node with this team | Every team and relay. **Share with another team** and **Remove** for the links that this person made on this relay. |
| Another owner or manager of the team | "Shared with this team" and the number of other teams. No names. |
| Anyone else | Nothing. |

The node decides this, not the relay. The relay tells the node the user, the role in the team and the owner of the link. The relay removes these headers from each client request.

To share a node with another team as the owner of its link:

1. Open the node page, then **Settings**.
2. Select **Share with another team**.
3. Select the team. You must be an owner or a manager of that team. For a team on another relay, first add a profile for that relay in **Profiles** (local UI only).
4. Select **Share**. Knoll makes a pairing code in that team, and the node uses it to join the team. You become the owner of the new link.

A link made with a pairing code belongs to the person who made the code.

## Relays are separate

- A relay never calls another Knoll server.
- No Knoll code has a built-in relay address. You always choose the relay.
- A sign-in on one relay gives no access to another relay.
- The only outbound calls of a relay go to SMTP and Stripe, and only when the operator sets them.

## What the relay can see

The relay ends the HTTPS connection of the browser or CLI, checks the permissions, and sends the call through the tunnel. So the relay process can see the traffic that it relays: the display (VNC), terminal input and output, files, and command output. Use a relay that you run yourself, or one whose operator you trust. See [Security](security.md).

## Manage the relay

The relay operator manages the users, teams and nodes of the relay. Open **Relays**, then select **Details** on the card of the relay. The details page has these tabs:

| Tab | Who sees it | What you can do |
|---|---|---|
| **Users** | operator | Search the users. Add a user, disable or enable a user, reset the login of a user, delete a user. |
| **Teams** | everyone: the operator sees every team, others see their own teams | Open a team. Make a new team with **New team**. The operator can also make a team for another user, rename a team, give it a new owner, or delete it. |
| **Nodes** | everyone: the operator sees every node, others see the nodes of their teams | Open a node, upgrade it. Add a node to a team where you are an owner or a manager (the operator: any team), see [Add a node](#add-a-node). The operator can also unlink a node from its team. |
| **Settings** | operator | Change the signup mode. See the public URL and the operator email. Choose and set up the secret store, unlock it, rotate, back up and restore the master key. Upgrade the relay. |

A user who is not the operator sees only their own accounts, teams and nodes.

What the operator actions do:

| Action | Result |
|---|---|
| Add a user | Knoll makes the account with no password and gives a one-time sign-in link. The link is valid for 7 days and works one time. Send it to the user. After the first sign-in, the user sets a password on the **Account** page. Without a team, the user gets an own team, like at signup. |
| Disable a user | The sessions of the user end, and the API tokens stop working. **Enable** undoes it. |
| Reset login | The sessions of the user end, the old password and older links stop working, and Knoll gives a new one-time sign-in link. |
| Delete a user | The account, its sessions and API tokens go. A team where the user is the only member is deleted too. Knoll refuses while the user is the last owner of a team with other members: give that team a new owner first. Dens of the user keep running, with an unknown creator. You cannot delete the operator. |
| New team | Knoll makes the team with the name and the slug. An empty slug comes from the name. The owner is you, or for the operator, any active user. The free team limit of plans applies to a user who makes their own team, not to the operator. The relay audit gets a `team_create` entry with who made the team and its owner. |
| Give a team a new owner | The user becomes the owner, and joins the team when not a member. The other owners become managers. |
| Delete a team | The members lose access, the nodes of the team are unlinked (as in **Unlink a node**), and the den records of the team go. Dens keep running on their machines. |
| Unlink a node | The node leaves the team: the relay forgets it, closes its tunnel, and its node token stops working. The link shows **relay rejected the node token** on the machine. The dens of the link keep running there until the owner of the machine runs `knoll link rm`, which deletes them. |

Every delete and unlink asks you to type the name of the user, team or node first.

The signup mode that the operator sets is saved in `relay.db`, and it applies at once. A saved mode wins over `--signup` (and `KNOLL_SIGNUP`). Without a saved mode, the flag applies. To use the flag again, select **Use the --signup flag** on the **Settings** tab, or run `knoll admin signup set default`.

The secret store works the same way: a store that the operator chooses on the **Settings** tab is saved in `relay.db` and replaces `--secrets-store`. See [Where the master key lives](secrets.md#where-the-master-key-lives).

The same actions in the CLI:

```sh
knoll admin users                                   # every user: state, operator, teams, last seen, created
knoll admin users create ann@example.com --name Ann # prints the one-time sign-in link
knoll admin users reset ann@example.com             # sessions end, prints a new link
knoll admin users delete ann@example.com            # asks first (--yes to skip)
knoll admin disable ann@example.com                 # sessions end, tokens stop working
knoll admin enable ann@example.com
knoll admin teams                                   # every team
knoll admin teams create "Build team" --owner bob@example.com   # --slug build; default owner: you
knoll admin teams rename build "Build team"
knoll admin teams transfer build bob@example.com
knoll admin teams delete build                      # asks first
knoll admin nodes                                   # every node registration
knoll admin nodes unlink build 3f9c2a1b7d4e         # asks first
knoll admin signup                                  # the mode, and where it comes from
knoll admin signup set invite                       # open, invite, closed or default
knoll admin usage
knoll admin secrets status                          # see Secrets: the master key store
knoll admin secrets stores                          # the key stores of the relay host
knoll admin secrets use systemd-creds               # choose the key store (stored, like the signup mode)
```

Only the operator can use these commands and the `/api/v1/admin/...` API. Anyone else gets HTTP 403. `POST /api/v1/admin/teams` with `{name, slug, owner_id}` makes a team for a user (`owner_id` is a user id or an email; relay feature `teams_admin`). A taken slug gets HTTP 409, a disabled owner HTTP 400.
