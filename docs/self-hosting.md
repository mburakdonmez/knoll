# Self-hosting Knoll

This guide shows how to run Knoll on your own server with Docker Compose.

| Setup | File | Use it when |
|---|---|---|
| Relay only | `deploy/compose/relay.yml` | You want a relay for users, teams and nodes. No dens run on this server. |
| All-in-one | `deploy/compose/all-in-one.yml` | You want a relay and dens on one server. Dens run in a private Docker Engine with gVisor. |
| Host Docker | `deploy/compose/host-docker.yml` | You want a relay and dens on one server, and you accept that Knoll controls the Docker Engine of the host. |

All commands in this guide start in the root of the Knoll repository.

## Requirements

- Docker Engine 24 or later with the Compose plugin, or Docker Desktop.
- A Linux host for the all-in-one setup. gVisor needs a Linux kernel. WSL2 works.
- For public hosting: a domain name and open TCP ports 80 and 443.

## Images

Each release publishes two images on the GitHub Container Registry (GHCR), for `linux/amd64` and `linux/arm64`:

| Image | What it is |
|---|---|
| `ghcr.io/mburakdonmez/knoll` | The Knoll server: runner, relay, web UI and API. All compose files use it. |
| `ghcr.io/mburakdonmez/knoll-dind` | Docker Engine with gVisor (`runsc`). Only `all-in-one.yml` uses it. |

The images are public: `docker pull` needs no login. Docker selects the image for the CPU of the host. Each image has these tags:

| Tag | Points to |
|---|---|
| `x.y.z`, for example `0.3.0` | That release. The tag does not move. |
| `x.y`, for example `0.2` | The newest release `x.y.*` |
| `latest` | The newest release. A version with a suffix, such as `1.0.0-rc.1`, gets only its `x.y.z` tag. |

The compose files use `latest`. To stay on one release, set `KNOLL_IMAGE=ghcr.io/mburakdonmez/knoll:0.3.0` (and `KNOLL_DIND_IMAGE` for `all-in-one.yml`).

Each compose file also knows how to build its images from source:

- To use the published images, run `docker compose -f <file> pull` before you start. `docker compose up` also pulls an image that is missing.
- To build from source, add `--build` to `docker compose up`.

The server image runs `knoll serve` as user `knoll` (uid 10001). It keeps all state in the volume at `/data` (`KNOLL_HOME`). To build it for two architectures:

```sh
docker buildx build -f deploy/docker/Dockerfile \
  --platform linux/amd64,linux/arm64 \
  --build-arg VERSION=v0.1.0 -t knoll:v0.1.0 .
```

## Relay only

A relay holds users and teams, and connects browsers to nodes. It runs no dens. It keeps everything in its own `relay.db` and calls no other Knoll server.

1. Start the relay:

   ```sh
   docker compose -f deploy/compose/relay.yml up -d
   ```

2. Make sure that the relay answers:

   ```sh
   curl http://127.0.0.1:7780/api/v1/relay/info
   ```

3. Open the relay to users. Use [Tailscale](#tailscale-only-hosting) or [Caddy](#public-hosting-with-caddy).

4. Open the relay URL in a browser and sign up. Each new user gets a first team. The first account needs the owner setup code and becomes the relay operator: get the code with `docker compose -f deploy/compose/relay.yml logs knoll | grep "setup code"` or `docker compose -f deploy/compose/relay.yml exec knoll cat /data/relay-setup-code`. See [The first account](relay.md#the-first-account-the-owner-setup-code). With `KNOLL_OWNER_EMAIL` set before the first start, that email is the operator. Without SMTP, the signup with that email also needs the code. Other accounts do not.

The relay listens on `127.0.0.1:7780` of the host. To listen on all interfaces, set `KNOLL_BIND=0.0.0.0`. Do not do this on a public server without HTTPS.

Plans are off by default: every team is unlimited. See [Teams, plans and billing](#teams-plans-and-billing).

## All-in-one

The all-in-one setup runs a relay and a runner on one server. The runner creates dens in a private Docker Engine (Docker-in-Docker). That engine has gVisor (`runsc`), and new dens use gVisor by default.

1. Set the owner email. The owner is the relay operator, can sign up while signup is closed, and this node joins the first team of the owner:

   ```sh
   export KNOLL_OWNER_EMAIL=you@example.com
   ```

2. Start the stack:

   ```sh
   docker compose -f deploy/compose/all-in-one.yml up -d
   ```

3. Open `http://127.0.0.1:7780` and sign up with the owner email. Without SMTP, give the owner setup code too: `docker compose -f deploy/compose/all-in-one.yml exec knoll cat /data/relay-setup-code`.

4. Make sure that the node is online. The node list in the UI shows it.

The stack has two containers:

| Service | What it does |
|---|---|
| `dind` | Docker Engine with gVisor. It runs privileged. It listens only on a unix socket in a shared volume. |
| `knoll` | `knoll serve --relay-host` with the runner. It uses the socket of `dind` and shares its network namespace. |

Ports on the host:

| Port | Listener | Auth |
|---|---|---|
| `127.0.0.1:7780` | Relay: UI and API for users and teams | User session or API token |
| `127.0.0.1:7777` | Local hub: UI, CLI and MCP of this node | Local token in `/data/local-token` |

To use the CLI of the node, run it in the container:

```sh
docker compose -f deploy/compose/all-in-one.yml exec knoll knoll den ls
```

Volumes:

| Volume | Content |
|---|---|
| `knoll_data` | Knoll state: `knoll.db`, `relay.db`, `local-token`, `config.json`, `node-id` |
| `knoll_engine` | The Docker Engine data of `dind`: den images, den containers and their files |
| `knoll_engine-socket` | The engine socket only |

Why Docker-in-Docker: the `dind` container is privileged, but the dens in it run in gVisor. A process in a den talks to the gVisor kernel, not to the host kernel. Knoll itself never gets access to the Docker Engine of the host.

The engine in `dind` starts `runsc` with `--platform=systrap --allow-suid --overlay2=none` (see `deploy/dind/daemon.json`). `--allow-suid` lets `sudo` work in a den. With `--overlay2=none`, changes to the root file system of a den stay after a stop and a start.

To check gVisor:

```sh
docker compose -f deploy/compose/all-in-one.yml exec dind \
  docker run --rm --runtime=runsc alpine uname -r
```

The output ends in `-gvisor`, for example `4.19.0-gvisor`.

## Host Docker

This setup uses the Docker Engine of the host. It has no Docker-in-Docker and no privileged container.

WARNING: Access to the Docker socket gives root access to the host. A person who controls Knoll, or who breaks out of a `runc` den, can control the host. Use this setup only on a machine that you can lose. Install gVisor in the host engine and use `runsc` to isolate the dens.

1. Get the group id of the Docker socket, as a container sees it:

   ```sh
   docker run --rm -v /var/run/docker.sock:/var/run/docker.sock alpine stat -c %g /var/run/docker.sock
   ```

2. Start the stack with that group id and the owner email:

   ```sh
   DOCKER_GID=<group id> KNOLL_OWNER_EMAIL=you@example.com \
     docker compose -f deploy/compose/host-docker.yml up -d
   ```

3. Open `http://127.0.0.1:7780` and sign up with the owner email. Without SMTP, give the owner setup code too: `docker compose -f deploy/compose/host-docker.yml exec knoll cat /data/relay-setup-code`.

Notes:

- The `knoll` container joins the default `bridge` network. Dens join the same network, so Knoll reaches their VNC ports by container IP.
- The runner uses `runsc` when the host engine has it, else `runc`. To install gVisor in a Linux engine, see <https://gvisor.dev/docs/user_guide/install/>. Give `runsc` the same `runtimeArgs` as in `deploy/dind/daemon.json`, so that `sudo` works and den files stay after a stop.
- The runner changes only containers with its own labels (`knoll.managed=true` and its node id). It does not touch other containers.

## Tailscale-only hosting

Use this when only devices in your tailnet must reach the relay. You need no domain and no open ports.

1. Start the relay or the all-in-one stack. Keep the default bind address `127.0.0.1`.
2. On the same host, give the relay an HTTPS address in your tailnet:

   ```sh
   tailscale serve --bg --https=443 http://127.0.0.1:7780
   ```

3. Set the public URL to the address that `tailscale serve status` shows, then restart:

   ```sh
   KNOLL_PUBLIC_URL=https://myhost.tailnet-name.ts.net docker compose -f deploy/compose/relay.yml up -d
   ```

To use a different port, use `--https=8443` and add `:8443` to the URL. To stop, run `tailscale serve --https=443 off`.

Tailscale gives no wildcard names, so routes need a port for each route ([Routes host](#a-port-for-each-route)):

1. Set the routes URL to a port range of the same name: `KNOLL_ROUTES_URL=https://myhost.tailnet-name.ts.net:28100-28149`. The relay listens on each port of the range, on the host of `--relay-listen`.
2. Give each port HTTPS on the same port number:

   ```sh
   for p in $(seq 28100 28149); do tailscale serve --bg --https=$p http://127.0.0.1:$p; done
   ```

   With Docker, also publish the range on `127.0.0.1`, like `"127.0.0.1:28100-28149:28100-28149"`.
3. Set `--trusted-proxy 127.0.0.1` (`KNOLL_TRUSTED_PROXY`), so that the IP allow lists of routes and the `X-Forwarded-For` of the apps see the tailnet address of the visitor, not `tailscale serve`. It applies to the routes ports too.
4. To stop, run `tailscale serve --https=<port> off` for each port.

## Public hosting with Caddy

The relay file has an optional Caddy service. Caddy gets a certificate from Let's Encrypt and forwards HTTPS to the relay. Caddy runs in the network namespace of the `knoll` service, so the relay sees it on `127.0.0.1`. The relay file sets `KNOLL_TRUSTED_PROXY=127.0.0.1`, so the relay reads the `X-Forwarded-*` headers of Caddy (login rate limits count per client, not per proxy).

1. Point a DNS record (A or AAAA) for your domain to the server.
2. Open TCP ports 80 and 443 (and UDP 443 for HTTP/3) in the firewall.
3. Start the relay with the `caddy` profile, and publish ports 80 and 443:

   ```sh
   export KNOLL_DOMAIN=relay.example.com
   export KNOLL_PUBLIC_URL=https://relay.example.com
   export KNOLL_HTTP_PUBLISH=80 KNOLL_HTTPS_PUBLISH=443
   docker compose -f deploy/compose/relay.yml --profile caddy up -d
   ```

4. Open `https://relay.example.com`.

Caddy forwards WebSocket connections (terminal, VNC and node tunnels) without extra settings. The relay port stays on `127.0.0.1`. Without the `caddy` profile, nothing listens on the Caddy ports, and they stay on `127.0.0.1:18080` and `127.0.0.1:18443`.

To put a proxy in front of the all-in-one stack, run it on the same host and forward the domain to `127.0.0.1:7780`. Set `KNOLL_TRUSTED_PROXY` to the address that the relay sees for the proxy. The relay reads `X-Forwarded-For`, `X-Forwarded-Host` and `X-Forwarded-Proto` only from the addresses in `KNOLL_TRUSTED_PROXY`.

A proxy in front of a relay must not limit the request body size on `/api/v1/nodes/*/clones/`. A [den clone](cli.md#clone-a-den) to another node sends the whole den through the relay in one request: a desktop den is about 1 GB. Caddy has no limit. For nginx, set `client_max_body_size 0;` and `proxy_request_buffering off;` for that path.

## Routes host

Routes share HTTP apps of dens ([Routes](routes.md)). Each route needs its own browser origin, so the app of one route cannot read another route with the cookies of a visitor. The routes URL (`--routes-url`, `KNOLL_ROUTES_URL`) has one of three forms:

| Routes URL | Address of a route | Needs |
|---|---|---|
| `https://*.apps.example.com` | `https://<name>--<team>.apps.example.com/f/<team>/<name>/` | A wildcard DNS record, and a certificate for each route host |
| `https://relay.example.com:28100-28149` | `https://relay.example.com:<port>/f/<team>/<name>/` | One open port for each route. Use it when you have no wildcard name, for example in a tailnet. |
| `https://apps.example.com` | `https://apps.example.com/f/<team>/<name>/` | Nothing more. One shared origin: routes run only while the relay has one team. The relay logs a warning. |

No route address may be the address of the relay UI.

### A host for each route

1. Point a wildcard DNS record (`*.apps.example.com`) and the bare name (`apps.example.com`) to the server.
2. Set the variables, and start the relay with the `caddy` profile:

   ```sh
   export KNOLL_ROUTES_DOMAIN=apps.example.com
   export KNOLL_ROUTES_URL='https://*.apps.example.com'
   docker compose -f deploy/compose/relay.yml --profile caddy up -d
   ```

The Caddyfile has a block for `KNOLL_ROUTES_DOMAIN` and its subdomains. Caddy gets a certificate for each route host on its first request (on-demand TLS). Before that, Caddy asks the relay (`GET /api/v1/relay/route-host?domain=`) whether the host is a route. So nobody can make Caddy get certificates for other names.

```
{$KNOLL_ROUTES_DOMAIN:routes.invalid}, *.{$KNOLL_ROUTES_DOMAIN:routes.invalid} {
	tls {
		on_demand
	}
	reverse_proxy 127.0.0.1:7780
}
```

A proxy with a wildcard certificate (DNS challenge) works too. The proxy must keep the `Host` header.

### A port for each route

1. Start the relay with a port range: `knoll serve --relay-host --routes-url https://relay.example.com:28100-28149`. The relay listens on each port of the range, on the host of `--relay-listen`. A relay without an address uses `127.0.0.1`: sufficient for a proxy on the same machine. For a proxy on another machine, set `--relay-listen` too. A route keeps its port until you delete it. When all ports are in use, a new route shows an error. Ask for a larger range.
2. Give each port HTTPS on the same port number. With Tailscale, see [Tailscale-only hosting](#tailscale-only-hosting).
3. The range must not overlap the relay ports (`--relay-ports`).

### Old routes and links

The relay keeps its saved routes. When you change the routes URL, each route gets an address of the new form. A link of the old shared form (`/f/<team>/<name>/...` on the relay address, or on the bare domain of a wildcard) answers `308` to the new address of the route. Keep the old routes name pointed to the relay for these links. A routes URL of one shared origin keeps working on a relay with one team. With more teams, its routes stop and show what the operator must do.

The operator can also set the routes URL and the allowed modes on the relay (`knoll admin entrances set --routes-url`, or `PATCH /api/v1/admin/entrances`). A saved value wins over the flag. Route addresses serve routes only: not the UI, the API or the install files.

## Relay ports

Relay ports are public TCP and UDP ports of the relay that lead to ports of dens ([Ports](ports.md#relay-ports)). They are off until the operator sets a range.

1. Set the range: `export KNOLL_RELAY_PORTS=20000-20099`, or `knoll serve --relay-host --relay-listen 0.0.0.0:7780 --relay-ports 20000-20099`. The ports bind on the host of `--relay-listen`. A relay without an address uses `127.0.0.1`, and no other machine can reach the ports. The compose files set the address.

   CAUTION: `0.0.0.0:7780` also opens the UI and the API of the relay, with plain HTTP. When a proxy on the same machine gives HTTPS, block port 7780 in the firewall.
2. Publish the range for TCP and UDP. The compose files have a commented `ports` example: `"20000-20099:20000-20099"` and `"20000-20099:20000-20099/udp"`.
3. Open the range in the firewall, for TCP and UDP.
4. Turn the mode `port` on: `PATCH /api/v1/admin/entrances` with `{"modes": ["team", "link", "connect", "port"]}`.

The operator can change the range at run time with `PATCH /api/v1/admin/entrances` (`relay_ports`). A saved value wins over the flag. The same call sets the default `limits` of public and link entrances. `PATCH /api/v1/admin/teams/{team}` with `entrance_limits` sets the limits of one team.

## Next to another service

A Knoll relay and node can run on a host where another service already uses the default ports, for example an older relay during a move to Knoll. Give each Knoll listener a free address. Each setting has a flag of `knoll serve`, an environment variable and a key in `config.json` of `KNOLL_HOME`:

| Listener | Flag | Environment | `config.json` | Default |
|---|---|---|---|---|
| Local hub: UI, CLI and MCP of the node | `--listen` | `KNOLL_LISTEN` | `listen` | `127.0.0.1:7777` |
| Relay: UI and API for users and nodes | `--relay-listen` | `KNOLL_RELAY_LISTEN` | `relay_listen` | `127.0.0.1:7780` |
| Routes ports (a port for each route) | `--routes-url https://<host>:<from>-<to>` | `KNOLL_ROUTES_URL` | `routes_url` | none |
| Relay ports | `--relay-ports <from>-<to>` | `KNOLL_RELAY_PORTS` | `relay_ports` | none |
| State folder | `--home` | `KNOLL_HOME` | | `~/.knoll` |

Example: the other service keeps `7777`, `7780`, `28100-28149` and `20000-20099`.

```sh
knoll serve --relay-host \
  --listen 127.0.0.1:7787 \
  --relay-listen 127.0.0.1:7790 \
  --public-url https://relay.example.com:8443 \
  --routes-url https://relay.example.com:28200-28249 \
  --relay-ports 20100-20199
```

- The routes ports and the relay ports bind on the host of `--relay-listen`. The two ranges must not overlap each other or a port of the other service.
- A routes URL or a relay port range that the operator saved (`knoll admin entrances set`, or `PATCH /api/v1/admin/entrances`) wins over the flag. Change the saved value too.
- A routes port that is in use stays closed: the relay logs `routes port is not free` and starts the other ports. A relay port that is in use gives an error on the entrance, with a free port.
- When the hub or the relay address is in use, `knoll serve` stops. The error names the address, and the flag, the environment variable and the `config.json` key that choose another one.
- `knoll serve` writes the real hub address to `listen` in `config.json` at each start. The CLI and MCP of the same `KNOLL_HOME` read it there, so they find the hub on its new port. `KNOLL_LISTEN` in the environment of a command wins.
- A relay without an address saves the default as `relay_listen` in `config.json` at its first start. The flag and the environment variable win over the saved address. Only `knoll move-server --to app` copies them to the file, because the app gets no flags.
- A second Knoll server on the same machine needs its own `--home`. A server locks `server.lock` in its `KNOLL_HOME` while it runs. A second server with the same folder waits at most 10 seconds for the first one to end, then it stops with "Another Knoll server uses the folder". Knoll 0.3.2 and older do not know this lock: there, only the port that is in use stops the second server.
- With `tailscale serve`, give the relay its own HTTPS port when the other service has `443`: `tailscale serve --bg --https=8443 http://127.0.0.1:7790`, and add `:8443` to `--public-url`. Give each routes port HTTPS on its own number, as in [Tailscale-only hosting](#tailscale-only-hosting).
- The nodes need no open ports: they connect to the relay URL. A node joins with that URL, for example `knoll link add --relay https://relay.example.com:8443 --code ABCD-EFGH`.

With Docker Compose, keep the ports in the container and change only the published host ports. Use another project name, so that the containers and volumes of the two stacks stay apart:

```sh
KNOLL_RELAY_PORT=7790 KNOLL_LOCAL_PORT=7787 \
  docker compose -p knoll-2 -f deploy/compose/all-in-one.yml up -d
```

The relay file also takes `KNOLL_HTTP_PUBLISH` and `KNOLL_HTTPS_PUBLISH` for Caddy (default `127.0.0.1:18080` and `127.0.0.1:18443`). Two Caddy services cannot both publish `80` and `443`: put one proxy in front of both services instead. Publish the relay port and routes port ranges with their new numbers.

## How nodes join

A node is a machine that runs `knoll serve` and creates dens. The node opens a tunnel to the relay, so the node needs no open ports. One node can join many teams, on one relay or on many relays. Each join is a separate link with its own node token, and the dens of one link are visible only through that link.

Join with a pairing code (no sign-in on the node):

1. A team owner or manager creates a pairing code in the relay UI, or runs `knoll pair` on a signed-in machine. The code is valid for 15 minutes and works one time.
2. On the node, run:

   ```sh
   knoll link add --relay https://relay.example.com --code ABCD-EFGH
   ```

   The person who made the code becomes the owner of the link. The owner can share the node with other teams.

Or sign in on the node, then link it to a team where you are an owner or manager. You become the owner of the link:

```sh
knoll login --relay https://relay.example.com
knoll link add --team build
```

The node then shows in the node list of the team. With plans on, a team refuses a node past `max_nodes`.

## Teams, plans and billing

Users sign in with a password, a browser confirmation (`knoll login` shows a code), a one-time login token, an API token, or an email link (needs SMTP). A user can be in many teams. Each team has the roles owner, manager, member and viewer, plus groups and permission rules. See [Teams and permissions](teams-and-permissions.md), [Authentication](authentication.md) and [Plans and billing](plans-and-billing.md).

Users and signup:

| Variable | Default | Meaning |
|---|---|---|
| `KNOLL_SIGNUP` | `open` (relay only), `closed` (all-in-one, host Docker) | `open`: anyone can sign up. `invite`: only with an invite link. `closed`: nobody (invites work only for existing users). The owner email can always sign up. A mode that the operator sets on the relay page (**Settings** tab) or with `knoll admin signup set` wins over this variable. |
| `KNOLL_OWNER_EMAIL` | the first user | The relay operator. Can sign up when signup is not open, manages users, teams, nodes and the signup mode on the relay page and with `knoll admin` (see [Relay](relay.md#manage-the-relay)), and owns the team of this node. Without it, the first account needs the [owner setup code](relay.md#the-first-account-the-owner-setup-code). With it and without SMTP, the signup with this email needs the code. |
| `KNOLL_PUBLIC_URL` | from the request | The base URL of links in emails, invites and the browser confirmation. Set it on a public relay. SMTP needs it: links in emails use only this URL. |
| `KNOLL_TRUSTED_PROXY` | none | Reverse proxies whose `X-Forwarded-*` headers count: IP addresses or CIDRs, separated by commas. `relay.yml` sets `127.0.0.1` for Caddy. |

Email (SMTP):

| Variable | Default | Meaning |
|---|---|---|
| `KNOLL_SMTP_URL` | none | `smtp://user:pass@host:587` (STARTTLS) or `smtps://user:pass@host:465` (TLS). Credentials are never sent without TLS. |
| `KNOLL_SMTP_FROM` | none | The sender, for example `Knoll <knoll@example.com>`. Needed with `KNOLL_SMTP_URL`. |
| `KNOLL_REQUIRE_EMAIL_VERIFICATION` | on with SMTP | New users must open a link in an email before they can use teams and nodes. Needs SMTP. `false` turns it off. |

Without SMTP the relay sends no email: managers see invite links in the team page and send them themselves, and email sign-in is off.

Plans:

| Variable | Default | Meaning |
|---|---|---|
| `KNOLL_PLANS` | `off` | `off`: every team is unlimited (self-host). `on`: the limits below apply. |
| `KNOLL_FREE_MEMBERS`, `KNOLL_FREE_NODES`, `KNOLL_FREE_DENS` | `2`, `3`, `5` | Limits of a team with no paid seats |
| `KNOLL_FREE_SEATS` | `2` | Seats that a team gets on top of its first purchase |
| `KNOLL_SEAT_MEMBERS`, `KNOLL_SEAT_NODES`, `KNOLL_SEAT_DENS` | `1`, `10`, `100` | What one seat gives |
| `KNOLL_SEAT_PRICE_USD` | `5` | Price of one seat per month |
| `KNOLL_FREE_TEAMS_PER_USER` | `1` | Free teams that one user may own |

With S paid seats a team has S + `KNOLL_FREE_SEATS` seats. With the defaults, 1 paid seat gives 3 seats: 3 members, 30 nodes and 300 dens. Pending invites count as members. A request past a limit gets HTTP 403 with the code `quota_exceeded`. Nothing is deleted when a plan gets smaller: new creates are refused until the team is under the limit.

Billing (Stripe) is on only when plans are on and all three variables are set. It also needs `KNOLL_PUBLIC_URL`.

| Variable | Meaning |
|---|---|
| `KNOLL_STRIPE_SECRET_KEY` | Secret API key (`sk_live_...`) |
| `KNOLL_STRIPE_WEBHOOK_SECRET` | Signing secret of the webhook endpoint (`whsec_...`) |
| `KNOLL_STRIPE_PRICE_ID` | The monthly per-seat price (`price_...`) |

In the Stripe dashboard, add a webhook endpoint `https://<your relay>/api/v1/billing/stripe/webhook` with the events `checkout.session.completed`, `customer.subscription.created`, `customer.subscription.updated`, `customer.subscription.deleted` and `invoice.payment_failed`. A team whose payment fails (`past_due`) keeps its paid limits for 7 days.

Example of a hosted relay with plans and billing, in a `.env` file next to `relay.yml`:

```sh
KNOLL_PUBLIC_URL=https://relay.example.com
KNOLL_DOMAIN=relay.example.com
KNOLL_HTTP_PUBLISH=80
KNOLL_HTTPS_PUBLISH=443
KNOLL_OWNER_EMAIL=ops@example.com
KNOLL_SIGNUP=open
KNOLL_PLANS=on
KNOLL_STRIPE_SECRET_KEY=sk_live_...
KNOLL_STRIPE_WEBHOOK_SECRET=whsec_...
KNOLL_STRIPE_PRICE_ID=price_...
KNOLL_SMTP_URL=smtp://apikey:secret@smtp.example.com:587
KNOLL_SMTP_FROM=Knoll <no-reply@example.com>
KNOLL_REQUIRE_EMAIL_VERIFICATION=true
```

The only outbound calls of a relay go to SMTP and Stripe, and only when you set them.

Other variables in the compose files:

| Variable | Default | Meaning |
|---|---|---|
| `KNOLL_BIND` | `127.0.0.1` | The host address of the relay port |
| `KNOLL_RELAY_PORT` | `7780` | The host port of the relay |
| `KNOLL_HTTP_PUBLISH`, `KNOLL_HTTPS_PUBLISH` | `127.0.0.1:18080`, `127.0.0.1:18443` | Relay file: the host ports of Caddy. Set `80` and `443` with the `caddy` profile. |
| `KNOLL_LOCAL_PORT` | `7777` | The host port of the local hub (always on `127.0.0.1`) |
| `KNOLL_RUNTIME` | `runsc` (all-in-one), `auto` (host Docker) | The runtime of new dens |
| `KNOLL_NODE_NAME` | `knoll` | The host name of the node container |
| `KNOLL_IMAGE`, `KNOLL_DIND_IMAGE` | published images | The images to run |
| `KNOLL_VERSION` | `dev` | The version in a source build |

Put these variables in a `.env` file next to the compose file, or export them in the shell.

Upgrading from a relay of version 0.1: the first start moves `relay.db` to the new layout in one transaction. Each account becomes a user with a team named "<name>'s team" that keeps its nodes, node tokens and sessions. Open pairing codes are dropped. Make a [backup](#backup) first.

## Upgrading

1. Get the new images:

   ```sh
   docker compose -f deploy/compose/relay.yml pull
   ```

   To build from source, update the repository with `git pull`, then use `--build` in the next step.

2. Restart with the new images:

   ```sh
   docker compose -f deploy/compose/relay.yml up -d
   ```

Use the same commands with `all-in-one.yml` or `host-docker.yml`. Make a [backup](#backup) before an upgrade.

Knoll does not update a container itself. On the **Relays** page, the operator sees the new version and these commands. A relay host that runs the `knoll` binary (from `install.sh` or a release archive) or the desktop app updates from the **Relays** page with **Upgrade relay**, or with `knoll relay upgrade`. See [Updates](updates.md#remote-upgrades).

## Secrets

A container has no OS key store, so team [secrets](secrets.md) need the `file` store with a passphrase file. Without it, secrets stay off.

1. Make a passphrase file next to the compose file:

   ```sh
   openssl rand -base64 32 > secrets-passphrase && chmod 600 secrets-passphrase
   ```

2. Mount it, and set the store, in a `compose.override.yml`:

   ```yaml
   services:
     knoll:
       environment:
         KNOLL_SECRETS_STORE: file
         KNOLL_SECRETS_PASSPHRASE_FILE: /run/secrets/knoll_secrets_passphrase
       secrets:
         - knoll_secrets_passphrase
   secrets:
     knoll_secrets_passphrase:
       file: ./secrets-passphrase
   ```

3. Start Knoll again, then run `knoll admin secrets status`.

The encrypted master key is `/data/relay/secrets.key` in the volume. Keep the passphrase file out of the volume and out of its backups. Also keep a key backup (`knoll admin secrets export-backup`) in a third place.

## Backup

All Knoll state is in the `/data` volume. The volume is `knoll-relay_data` for the relay file and `knoll_data` for the other files. The databases are SQLite files, so stop Knoll before you copy them.

1. Stop Knoll:

   ```sh
   docker compose -f deploy/compose/relay.yml stop knoll
   ```

2. Copy the volume to a file:

   ```sh
   docker run --rm -v knoll-relay_data:/data:ro -v "$PWD":/backup alpine \
     tar czf /backup/knoll-data.tgz -C /data .
   ```

3. Start Knoll:

   ```sh
   docker compose -f deploy/compose/relay.yml start knoll
   ```

To restore, stop Knoll, extract the file into the volume with `tar xzf`, and start Knoll again.

The files of dens are not in `/data`. In the all-in-one setup they are in the `knoll_engine` volume. To keep a file from a den, copy it out with `knoll den cp`.

## Windows

Docker Desktop works. It runs dens with `runc`, because its engine has no gVisor.

For better isolation, use WSL2 with Docker Engine and gVisor:

1. Install Ubuntu in WSL2.
2. Install Docker Engine in Ubuntu (not Docker Desktop).
3. Install gVisor in that engine. See <https://gvisor.dev/docs/user_guide/install/>.
4. Run Knoll in Ubuntu, or use the all-in-one setup.

The all-in-one setup also works with Docker Desktop, because gVisor runs in the `dind` container.
