# Knoll architecture and contracts

Knoll runs isolated environments, called **dens**, for people and AI agents. A den is a Linux container with a desktop (XFCE, seen through VNC) or a shell only. One binary, `knoll`, is the runner, the local API and UI server, the CLI, the MCP server and the relay.

This file is the contract between the parts of the code. Change it before you change an interface.

For the user documentation, see the [documentation index](README.md).

## Terms

| Term | Meaning |
|---|---|
| den | One isolated environment. Kind `desktop` (XFCE + VNC + input tools) or `shell` (no display). |
| node | A machine that runs the Knoll runner and creates dens on it. |
| runner | The part of `knoll serve` that manages dens on this node through a backend. |
| backend | How dens run. First backend: `docker` (Docker Engine API, honors `DOCKER_HOST`). |
| engine | Where dens run: `docker` (an existing Docker engine) or `builtin` (the engine Knoll runs). The UI calls it a **runtime**. Every engine that answers is usable at the same time. One engine is the **default** for new dens. |
| isolation | The OCI runtime of a den container: `runc`, `runsc` (gVisor). `auto` picks `runsc` when the engine has it, else `runc`. |
| den image | `knoll/desktop:<image version>` or `knoll/shell:<image version>` on one engine. A node prepares them explicitly (download or build) before it creates dens of that kind. |
| relay | Rendezvous server that lets accounts reach their nodes from anywhere. Baked into `knoll`. |
| relay mode | `off` (single machine), `host` (this process also runs a relay), `connect` (this node and its UI use a remote relay). |
| account | A user on a relay (email + password). Has a plan with limits. |
| pairing code | Short one-time code that attaches a node to an account without a password on that node. |

Never use the words "space", "computer" or "cua" in code, UI or docs.

## Process layout

```mermaid
flowchart LR
  subgraph NodeA["knoll serve (relay=connect)"]
    R1[runner] --> NA1[nodeapi handler]
    NA1 --> H1[hub]
    H1 --> L1["local listener 127.0.0.1:7777<br/>UI + /api/v1 (local token)"]
    T1[tunnel client] -- "wss /api/v1/tunnel + yamux" --> RH
    NA1 --> T1
  end
  subgraph Relay["knoll serve (relay=host, --no-runner)"]
    RH[relay] --> L2["relay listener :7780<br/>UI + /api/v1 (account session)"]
  end
  Browser --> L2
  Desktop["desktop app (webview)"] --> L1
  CLI["knoll CLI / knoll mcp"] --> L1
  H1 -- "account session" --> RH
```

- `nodeapi` serves one node's dens. It is mounted for the local node by the hub and served over the tunnel to the relay.
- `hub` is what the UI, CLI and MCP talk to. It lists nodes (the local node plus the account's relay nodes) and routes `/api/v1/nodes/{node_id}/...` to the local `nodeapi` or through the relay.
- The relay exposes the same `/api/v1/nodes` shape, so the same web UI works in a browser against a relay and in the desktop app against the local hub.

## Repository layout and ownership

| Path | Owner slice | Content |
|---|---|---|
| `internal/model` | shared (do not change without updating this file) | JSON types of every API below |
| `internal/runner`, `internal/jobs`, `internal/backend/...`, `internal/store`, `internal/activity`, `internal/nodeapi`, `images/` | runner | Den lifecycle on every engine, the node job queue, image preparation and node prepare, Docker backend, SQLite store, the activity log of the dens (`activity.db`), node HTTP API, den images |
| `internal/relay`, `internal/tunnel`, `internal/hub`, `internal/server`, `cmd/knoll/main.go`, `cmd/knoll/serve.go`, `cmd/knoll/relay.go` | relay | Relay host, tunnel client, aggregator, process composition, root CLI |
| `ui/`, `internal/web` | ui | React + Vite + TypeScript UI, embedded with `go:embed` |
| `internal/apiclient`, `cmd/knoll/den.go`, `cmd/knoll/node.go`, `cmd/knoll/mcp.go`, `internal/mcp` | agent tools | Go client, CLI commands, MCP server |
| `internal/agents`, `cmd/knoll/agents.go`, `internal/server/agents.go`, `internal/hub/agents.go` | agent tools | The embedded agent skills (`internal/agents/skills/*/SKILL.md`), the harness table, the JSONC, TOML and YAML editors, install, remove and update of skills and MCP entries; `$KNOLL_HOME/agents.json` remembers what Knoll wrote. It never runs a harness. |
| `deploy/` , `docs/self-hosting.md` | deploy | Server image, compose files (relay only, all-in-one with Docker-in-Docker + gVisor) |
| `desktop/`, `.github/workflows/`, `Makefile` packaging targets | desktop | Desktop app for macOS, Windows, Linux, CI and releases |
| `internal/engine/...` | engine | The builtin engine per OS (Lima VM on macOS, static Docker + runsc service on Linux, WSL2 distro on Windows) |
| `internal/configfile` | relay | The only writer of `config.json`: `Update`, `Get`, `Set`, `Read`, `WriteAtomic` (process mutex + file lock, atomic 0600 writes, unknown keys kept) |
| `internal/authz` | authz | The pure permission engine (no I/O) |
| `internal/secrets` | relay | Envelope encryption of team secrets, the master key stores (`file`, `keychain`, `dpapi`, `secret-service`, `systemd-creds`) and the `Manager` (see [Secrets](#secrets)) |
| `internal/billing` | billing | Stripe checkout, portal, webhooks behind the `Provider` interface |
| `internal/profiles` | cli | `profiles.json`: profiles, current profile, sessions (used by the CLI, MCP, hub and desktop app) |
| `internal/mailer` | relay | SMTP sender and the "not configured" fallback |
| `scripts/install.sh`, `scripts/install.ps1` | cli | Standalone CLI installers |
| `internal/update`, `cmd/knoll/update.go`, `scripts/release-key.sh` | updates | Release check (GitHub or mirror), signature and checksum check, resumable download, install per packaging (self, `brew upgrade`, the `.deb` and system installs through the root helper), the update manager behind `/api/v1/updates`, `knoll update` (and the hidden `knoll update run`: the updater process that installs, starts the new version and rolls back, with its run files in `updates/run/`. The binary of the new version runs it, after the checks in `newupdater.go`; else the installed one), the root operations of updates (`rootops*.go`: `binary.*`, `helper.update`, `deb.install`, `service.restart`), the release signing key |
| `internal/roothelper`, `cmd/knoll/roothelper.go` | root helper | The root helper (`knoll root-helper serve`, a root service with a closed list of operations on a local socket or pipe, peer-uid auth), its client, its config, its install per OS (systemd, LaunchDaemon, Windows service) and the one-time setup (`root-helper setup`, sudo, pkexec, osascript, UAC). The engine adds its root operations in `internal/engine/rootops_linux.go`. See [security](security.md#the-root-helper) |

Go module: `github.com/mburakdonmez/knoll`. CLI framework: `github.com/spf13/cobra`. The root command is the package-level `var rootCmd` in `cmd/knoll/main.go`. Other files add commands in `func init() { rootCmd.AddCommand(...) }`.

## Configuration

Flags win over environment variables, which win over `$KNOLL_HOME/config.json`, which wins over defaults.

| Env | Flag | Default | Meaning |
|---|---|---|---|
| `KNOLL_HOME` | `--home` | `~/.knoll` | State: `knoll.db`, `activity.db` (the activity log of the dens), `relay.db`, `local-token`, `config.json`, `profiles.json`, `node-id`, `images/` (release image downloads), `build-times.json`, `image-updates.json`, `recordings/` (default folder of node recordings), `local-recordings.json` (recordings of the local hub) |
| `KNOLL_LISTEN` | `--listen` | `127.0.0.1:7777` | Local UI + hub API (local token auth) |
| `KNOLL_RELAY_HOST` | `--relay-host` | false | This process also runs a relay |
| `KNOLL_RELAY_LISTEN` | `--relay-listen` | `127.0.0.1:7780` (`0.0.0.0:7780` when `KNOLL_HOME` has a `relay.db` from before) | Relay listener (UI + relay API, user auth) |
| `KNOLL_PUBLIC_URL` | `--public-url` | from request | Public base URL of a relay host (links in emails, device login, invites). Emails use only it: SMTP needs it. |
| `KNOLL_TRUSTED_PROXY` | `--trusted-proxy` | none | Reverse proxies (IPs or CIDRs, comma-separated) whose `X-Forwarded-For`, `-Host` and `-Proto` count |
| `KNOLL_ROUTES_URL` | `--routes-url` | none | Routes URL of a relay: `https://*.<domain>` (route at `https://<name>--<team>.<domain>/f/<team>/<name>/`), `https://<host>:<from>-<to>` (a port for each route, the relay listens on the range on the host of `--relay-listen`), or `https://<host>` (one shared origin: routes run only while the relay has one team). No route address may be the public URL. The port range must not overlap `--relay-ports`. A value saved with `PATCH /api/v1/admin/entrances` wins. |
| `KNOLL_RELAY_PORTS` | `--relay-ports` | none | Port range of relay port entrances, like `20000-20099`. The ports bind on the host of `--relay-listen`. A value saved with `PATCH /api/v1/admin/entrances` wins. |
| `KNOLL_NO_RUNNER` | `--no-runner` | false | Do not run dens here (relay-only deploy) |
| `KNOLL_RUNTIME` | `--runtime` | `auto` | Default isolation for new dens (`auto`, `runc`, `runsc`) |
| `KNOLL_SIGNUP` | `--signup` | `open` | `open`, `invite` (only with an invite) or `closed` (relay host) |
| `KNOLL_OWNER_EMAIL` | `--owner-email` | first user that signs up | Relay operator. Owns the team of the host's own runner. May sign up when signup is not open. Without it, the first signup needs the owner setup code (`relay-setup-code` in `KNOLL_HOME`). With it and without email verification, the signup with this email needs the code. |
| `KNOLL_INSECURE_RELAY` | `--insecure-relay` | false | Allow `http://` relay URLs that are not loopback |
| `KNOLL_NODE_NAME` | `--node-name` | host name | Display name of this node |
| `KNOLL_PLANS` | `--plans` | `off` | `on` enables plan limits (hosted cloud). `off`: every team is unlimited (self-host default). |
| `KNOLL_FREE_MEMBERS` / `_NODES` / `_DENS` / `_SEATS` | `--free-members` … | `2` / `3` / `5` / `2` | Free plan of a team, and the free seats that upgrade with the first purchase |
| `KNOLL_SEAT_MEMBERS` / `_NODES` / `_DENS` | `--seat-members` … | `1` / `10` / `100` | What one seat gives |
| `KNOLL_SEAT_PRICE_USD` | `--seat-price-usd` | `5` | Price of one seat per month, for display and checkout |
| `KNOLL_FREE_TEAMS_PER_USER` | `--free-teams-per-user` | `1` | Free teams one user may own when plans are on |
| `KNOLL_STRIPE_SECRET_KEY`, `KNOLL_STRIPE_WEBHOOK_SECRET`, `KNOLL_STRIPE_PRICE_ID` | | none | Billing. Checkout is on only when plans are on and all three are set. |
| `KNOLL_SMTP_URL` | `--smtp-url` | none | `smtp(s)://user:pass@host:port`; with `KNOLL_SMTP_FROM`. Without it, emails are not sent: invite links are shown to managers, email login is off. |
| `KNOLL_REQUIRE_EMAIL_VERIFICATION` | `--require-email-verification` | on with SMTP | New users must confirm their email (needs SMTP) |
| `KNOLL_SECRETS_STORE` | `--secrets-store` | `auto` | Master key store of the team secrets (relay host): `auto`, `keychain`, `dpapi`, `secret-service`, `systemd-creds`, `file`, `file:plain`, `off` ([secrets](secrets.md)). Also `secrets_store` in `config.json`. A store that the operator chooses (`relay_settings` in `relay.db`) replaces it. |
| `KNOLL_SECRETS_PASSPHRASE_FILE` | `--secrets-passphrase-file` | none | Passphrase file of the `file` store. Also `secrets_passphrase_file`. Without it, the operator types the passphrase, and secrets start locked. |
| `KNOLL_SECRETS_VERSIONS` | `--secrets-versions` | `10` | Versions kept for each secret. Also `secrets_versions`. |
| `DOCKER_HOST` | | engine default | Docker endpoint of the runner |
| `KNOLL_UPDATE_BASE` | | GitHub releases | Release mirror for updates and for the release den images: `<base>/latest/download/` and `<base>/download/v<version>/` ([updates](updates.md)) |
| `KNOLL_RELEASE_TOKEN` | | none | Optional GitHub token for the releases, when the setting `update_token` is empty: it raises the GitHub limit for requests without a token, and it reads a private fork |

`config.json` (0600, unknown keys are kept, written only through `internal/configfile`) stores the settings keys `listen` (rewritten with the real address on each start), `node_name`, `relay_host`, `relay_listen`, `runtime`, `no_runner`, `onboarded`, `notch_view`, `notch_max_items` (1–10, default 5), `notch_previews` (default on), `install_cli`, the runner keys `default_engine` (a `config.json` with the old key `engine` is migrated on start), `docker_endpoint`, `image_source` (`release` default, `build`), `image_update_mode` (`auto`, `ask` default, `off`), `engine_auto_update` (default on: update gVisor of the built-in runtime one time after an update; the last update is in `builtin_gvisor_update`) and `record_folders` (the allowed recording folders, see [Recording](#recording)), `agents_auto_update` (default on: refresh the AI agent skills and MCP entries that Knoll installed after an update), `start_at_login` (default off: the desktop app starts in the background at login, see [CLI distribution](#cli-distribution)), the update keys `update_mode` (`auto`, `ask` default, `off`), `update_channel` (`stable` default, `beta`) and `update_token` (owned by `internal/update`; the API never returns the token, only `update_token_set`), and `links` (node links with their node tokens). `profiles.json` (0600, through `internal/configfile`) holds the client profiles with their session tokens and the current profile. In `PUT /api/v1/settings`, a missing or null field keeps the current value; `update_token: ""` removes the token. An unknown `image_source` or `image_update_mode`, or a `notch_max_items` outside 1–10, answers 400. When no engine is saved, the runner uses Docker when it answers, else the builtin engine when it runs, and does not save that pick.

Client-side env vars: `KNOLL_PROFILE` (the `--profile` fallback), `KNOLL_TOKEN` (the `--token` fallback), `KNOLL_MCP_TOKEN` (the `knoll mcp --http-token` fallback).

Both listeners answer `GET /healthz` without auth. The local listener also serves `GET /licenses/{LICENSE,NOTICE,THIRD_PARTY_LICENSES}` without auth (the files embedded in the root package `knoll`). `?token=` is accepted only on WebSocket upgrades.

## Auth

- **Local listener:** every `/api/v1` request needs `Authorization: Bearer <local token>` (file `$KNOLL_HOME/local-token`, 0600, 32 random bytes hex, created on first start). WebSocket requests may pass `?token=` instead, because browsers cannot set headers on WebSockets. The UI reads the token from the URL fragment `#token=` once and keeps it in `sessionStorage`.
- **Relay listener:** `Authorization: Bearer <session or API token>`. Sessions (`ws_` prefix, 30 days, renewed on use) come from any login form below. API tokens (`wt_` prefix) are long-lived and may be limited to one team. The current team of a request is `X-Knoll-Team: <team id or slug>` (or `?team=`), else the user's first team by name.
- **Tunnel:** a node authenticates with the node token of one link. Requests through that tunnel carry `X-Knoll-User` and `X-Knoll-Team`, set by the relay (the relay drops any client copy). Proxied Node API calls also carry `X-Knoll-Role` (the caller's role in the team) and `X-Knoll-Link-Owner` (the owner of the registration, when known). The node serves them with the link's scope (below).
- **Activity actor headers:** every proxied call and the view-only VNC dial also carry `X-Knoll-User-Email`, `X-Knoll-Token-Name` (with an API token), `X-Knoll-Client-IP` (the rate limit rule: `X-Forwarded-For` only from a `--trusted-proxy` peer), `X-Knoll-Request-Id` (16 random hex) and `X-Knoll-Relay` (the host of the public URL, else the request host). The relay passes a cleaned copy of the client's `X-Knoll-Client` and `X-Knoll-Agent` (lowercase, `[a-z0-9._:-]`, 1–40 characters, else dropped). After a tag change and `POST /api/v1/port-urls`, the relay sends `den.tags` and `port_link.create` to `POST /api/v1/dens/{id}/activity/events` of the node, in the background, when the node has the `activity` feature.
- Passwords: bcrypt (cost 12). All tokens: random, stored hashed (SHA-256) on the relay.

### Login forms (relay)

| Form | Flow |
|---|---|
| Password | `POST /api/v1/auth/signup` or `/auth/login` with `model.Credentials` → `model.Session` |
| Browser confirmation (device code) | Client: `POST /api/v1/auth/device` → `model.DeviceAuth`, shows `verification_uri_complete` and the user code, then polls `POST /api/v1/auth/device/token`. Browser (signed in): `/device?code=ABCD-EFGH` page → `POST /api/v1/auth/device/approve`. Codes live 10 minutes. |
| One-time login token | A signed-in user: `POST /api/v1/auth/login-tokens` → `model.LoginToken` (10 minutes, one use). Other client: `POST /api/v1/auth/token-login` → `model.Session` (`knoll login --token wl_…`). |
| API token | `POST /api/v1/tokens` → `model.APIToken` (`wt_…`). Use it as the bearer directly (`knoll login --api-token`, CI, MCP over HTTP). |
| Email link (when SMTP is set) | `POST /api/v1/auth/email-link` sends `/login/email?token=…`. The page calls `POST /api/v1/auth/email-link/verify` → `model.Session`. Always 204, so emails cannot be probed. |
| Invite | `GET /api/v1/invites/{token}` (no auth) → `model.InviteInfo`. Accept: signed in → `POST /api/v1/invites/{token}/accept`; new user → signup with `invite` token in the body, which also verifies the email. |

Also: `POST /api/v1/auth/logout`, `POST /api/v1/auth/password` (`model.PasswordChangeRequest`), `GET /api/v1/sessions`, `DELETE /api/v1/sessions/{id}`, `POST /api/v1/auth/verify-email` (token from the email), `PATCH /api/v1/me` (`{"name"}` → `model.User`), `GET /api/v1/auth/device?code=` (signed in: `{user_code, client, expires_at}` for the approval page). Login and signup are rate limited per client IP (`X-Forwarded-For` only from `--trusted-proxy` peers). On a relay without owner (no `--owner-email`, no user), `POST /api/v1/auth/signup` needs `setup_code` (`model.Credentials.SetupCode`), and `GET /api/v1/relay/info` has `owner_setup: true`. With `--owner-email`, without email verification and without a user with that email, a signup with that email needs `setup_code`, and the info has `owner_setup_email: true`. `POST /api/v1/nodes/register` with an id that another user registered in the team answers 409, unless `node_tokens` has its current node token.

UI routes that relay emails, CLI output and Stripe return to: `/invite?token=`, `/login/email?token=`, `/verify-email?token=`, `/device?code=`, `/teams/<team id>/billing?checkout=success|cancel|updated`, `/profiles?add=1` (local).

### Self-hosted relays are separate

A relay keeps everything in its own `relay.db` (SQLite): users, teams, members, groups, rules, invites, sessions, tokens, nodes, links and billing state. It never calls another Knoll server, and no Knoll code has a built-in default relay URL. A client stores one session per relay (one profile each), so a login on one relay gives no access to another. The only outbound calls a relay makes are to SMTP and Stripe when the operator configures them. A relay host does not check for updates. Other processes check GitHub releases (or `KNOLL_UPDATE_BASE`) in update modes `auto` and `ask`; mode `off` makes no call.

## Go interfaces between slices

```go
// internal/runner (runner slice)
type Config struct {
	Home           string // $KNOLL_HOME
	NodeID         string // stable, from $KNOLL_HOME/node-id
	NodeName       string
	DefaultRuntime string // auto, runc, runsc
	Version        string
	Jobs           *jobs.Queue // the node job queue (shared with the update manager)
}
func New(ctx context.Context, cfg Config) (*Runner, error) // connects to the engine, opens the store, reconciles state
func (r *Runner) Close() error

// internal/jobs (runner slice): the node job queue (see Node jobs).
type Spec struct {
	Kind, Title, Engine, Target string
	Heavy    bool     // runtime, image_load, image_build: one heavy job per engine at a time
	After    []string // job ids that must end "done" first
	Run      func(ctx context.Context, report func(*model.Progress)) error
	Key      string   // dedupe: Enqueue of a queued or running Key returns that job
	OnCancel func()   // cleanup after a cancel
}
func New(nodeID string, opts ...Option) *Queue // WithRetention(d), default 1h; WithClock(fn) for tests
func (q *Queue) Enqueue(s Spec) model.Job
func (q *Queue) List() []model.Job
func (q *Queue) Get(id string) (model.Job, bool)
func (q *Queue) Cancel(ctx context.Context, id string) (model.Job, error)
func (q *Queue) Retry(id string) (model.Job, error)
func (q *Queue) Find(kind, engine, target string) (model.Job, bool) // queued or running
func (q *Queue) Busy(kind string) bool
func (q *Queue) Close()

// internal/runner (runner slice): Config.Clones CloneRelay. The server implements it; nil: a clone to another node answers 503.
type CloneRelay interface {
	Prepare(ctx context.Context, linkID, cloneID string, m model.CloneManifest) (model.Den, error)
	Send(ctx context.Context, linkID, cloneID, section string, body io.Reader) (model.CloneSection, error) // body: zstd
	Finish(ctx context.Context, linkID, cloneID string, f model.CloneFinish) (model.Den, error)
	State(ctx context.Context, linkID, cloneID string) (model.CloneState, error)
	Abort(ctx context.Context, linkID, cloneID string) error
}

// internal/nodeapi (runner slice): the Node API below, rooted at "/".
func New(r *runner.Runner) http.Handler

// internal/web (ui slice): the built SPA. Unknown paths outside /api/ fall back to index.html.
func Handler() http.Handler

// internal/server (relay slice): the whole `knoll serve` process.
type Config struct { /* every row of the Configuration table */ }
func ConfigFromEnv() (Config, error)     // env + config.json + defaults
func Start(ctx context.Context, cfg Config) (*Server, error)
func (s *Server) LocalURL() string        // http://127.0.0.1:7777
func (s *Server) LocalToken() string
func (s *Server) Close() error

// internal/apiclient (agent tools slice): typed client of the hub API.
func New(baseURL, token string) *Client  // baseURL of a local hub or a relay
func FromHome(home string) (*Client, error) // reads config.json + local-token, targets the local listener
```

## Node API

Served by `nodeapi.New(...)`. Paths are relative to the node root. All bodies are JSON unless stated. Errors: HTTP status plus a `model.ErrorBody` body `{"error":{"code":"...","message":"..."}}`. Error codes are the `model.Err*` constants: `not_found`, `bad_request`, `conflict`, `quota_exceeded`, `unauthorized`, `forbidden`, `unavailable`, `internal`. Some errors add `detail`: `image_missing` (with `kind` and `engine`) and `engine_not_ready` (with `engine`).

| Method | Path | Body | Response |
|---|---|---|---|
| GET | `/api/v1/node` | | `model.NodeInfo`: `default_engine`, `engines` (each `{id, name, default, ready, engine, os, arch, isolations, kinds, hints, capacity, default_resources, dens}`; a ready engine has `capacity` `{cpus, memory_mb, disk_free_mb}` and `default_resources` `{desktop, shell}`), `images` (`{kind, status}` of the default engine), `ready` (the default engine is ready and each of its den images is `ready` or `outdated`), `image_update_mode` and `image_source`. |
| GET | `/api/v1/dens` | | `[]model.Den` |
| POST | `/api/v1/dens` | `model.CreateDenRequest` (`engine` empty = the default engine; `isolation`) | 201 `model.Den` (state `creating`), `resources` = the limits it got. An `outdated` image is usable: the den uses the newest older tag. 409 `image_missing` when no version of the den image of the kind is on that engine (nothing starts). 409 `engine_not_ready` when that engine does not answer. 503 when the node has no engine at all. A custom `image` is pulled; the den shows the pull in `progress`. |
| GET | `/api/v1/dens/{id}` | | `model.Den`. 404 for a den that was deleted when it stopped names the reason for 15 minutes. |
| PATCH | `/api/v1/dens/{id}` | `model.UpdateDenRequest` (`delete_on_stop`) | `model.Den`. Node feature `delete_on_stop`. 409 when `delete_on_stop` turns on and the den does not run. The relay needs `manage`, and also `delete` to turn it on. |
| DELETE | `/api/v1/dens/{id}` | | 204 |
| POST | `/api/v1/dens/{id}/start` | | `model.Den`. In the state `error` the container can still run: then the node waits for the den again. 404 for a den with `delete_on_stop` whose container does not run: the node deletes it. |
| POST | `/api/v1/dens/{id}/stop` | | `model.Den`. In the state `stopped` the node asks the engine: a canceled start or restart can leave the container running, and the stop then stops it. A den with `delete_on_stop` is deleted: `deleted` is true. |
| POST | `/api/v1/dens/{id}/restart` | | `model.Den`: stop and start as one action, a den with `delete_on_stop` stays. In the state `error` the node also stops a container that still runs. A den whose container does not run only starts. The node gets the values of the secrets first. If it cannot get them, or if the stop fails, the restart ends and a container that runs is not stopped. From the stop to the injection of the secrets, a cancel of the call has no effect. The stop has a limit of 90 s. The start with the injection has 60 s. After a failed injection, the node stops the container again (30 s more). From `error`, the state is `stopped` until the secrets are in the den, then `error` again with the old text while the node waits until the den is ready. A cancel ends this wait and changes no state. Node feature `delete_on_stop`. |
| POST | `/api/v1/dens/{id}/exec` | `model.ExecRequest` | `model.ExecResult` |
| GET | `/api/v1/dens/{id}/files?path=/abs/path` | | file bytes (`application/octet-stream`), 404 when missing, 400 for a folder. `Range: bytes=a-b` → 206 with `Content-Range`. Headers `Accept-Ranges`, `Last-Modified`, `X-Knoll-Mtime` (RFC 3339, same as `FileEntry.mtime`) |
| PUT | `/api/v1/dens/{id}/files?path=/abs/path&if_mtime=` | raw bytes (streamed, up to 64 GiB) | 204 (parents created). Written to a temp file, then renamed. With `if_mtime`: 412, detail `modified`, when the file has another mtime or is gone |
| GET | `/api/v1/dens/{id}/fs/list?path=&hidden=1` | | `model.FileList`: folders first, then by name. Without `hidden=1` dot names are left out |
| GET | `/api/v1/dens/{id}/fs/stat?path=` | | `model.FileStat` (a link is described as a link) |
| POST | `/api/v1/dens/{id}/fs/mkdir` | `model.MkdirRequest` | `model.FileStat`; 409 detail `exists` |
| POST | `/api/v1/dens/{id}/fs/move`, `/fs/copy` | `model.MoveRequest` (`to` is the full new path) | `model.FileStat`; 409 detail `exists` without `overwrite`; 400 into itself |
| POST | `/api/v1/dens/{id}/fs/delete` | `model.DeleteRequest` | 204; 409 detail `not_empty` without `recursive`; nothing is deleted when one path is missing |
| POST | `/api/v1/dens/{id}/fs/chmod` | `model.ChmodRequest` (octal) | `model.FileStat` |
| GET | `/api/v1/dens/{id}/fs/du?path=` | | `model.DiskUsage` |
| GET | `/api/v1/dens/{id}/fs/archive?path=&path=&format=tar.gz\|zip` | | streamed archive of paths in one folder; unreadable files are listed in `knoll-archive-errors.txt` in the archive |
| PUT | `/api/v1/dens/{id}/fs/archive?path=/folder` | tar or tar.gz | 204; unpacked into the folder. Absolute names, `..`, devices and fifos are dropped |
| GET | `/api/v1/dens/{id}/screenshot` | | `image/png`; 409 `conflict` for `shell` dens |
| POST | `/api/v1/dens/{id}/screenshot` | `model.ScreenshotSaveRequest` `{dir?, name?}` | `model.SavedFile` `{path, bytes}`: a PNG written on the node host. `dir` follows the folder rules of [Recording](#recording) (403 `forbidden` outside them). |
| GET | `/api/v1/dens/{id}/recordings` | | `[]model.Recording` of the den, newest first: node recordings that run or ended |
| POST | `/api/v1/dens/{id}/recordings` | `model.RecordingRequest` `{dir?, name?, format, fps, scale, max_duration_sec, max_bytes}` | 201 `model.Recording` (state `running`, `job_id`). 409 for a `shell` den, a den that does not run, or a Desktop image without the encoder. 403 `forbidden` for a folder outside the allowed folders, 400 for bad options. |
| GET | `/api/v1/dens/{id}/recordings/{rec}` | | `model.Recording` |
| POST | `/api/v1/dens/{id}/recordings/{rec}/stop` | | `model.Recording` after the file is complete (`done`). A recording that ended answers as it is. |
| GET | `/api/v1/metrics/current` | | `model.MetricsCurrent`: the latest sample of the node and of each den in the link scope ([usage](usage.md)) |
| GET | `/api/v1/metrics/node?from=&to=&step=` | | `model.MetricHistory` of the node; the step picks the tier (10 s, 1 min, 15 min, 1 h) |
| GET | `/api/v1/metrics/dens/{id}?from=&to=&step=` | | `model.MetricHistory` of a den; a deleted den keeps it 7 days |
| GET | `/api/v1/metrics/dens/{id}/processes?limit=` | | `model.ProcessList`: one exec that reads `/proc`; needs `use` |
| GET | `/api/v1/dens/{id}/activity?before=&after=&limit=&since=&until=&group=&actor=&q=&session=&detailed=1&wait=` | | `model.ActivityPage` newest first ([Activity log](#activity-log)). `limit` 100 (max 1000). `detailed=1` adds the detailed entries. `wait` (0–30 s) with `after` waits for newer entries. A deleted den answers for 7 days. |
| GET | `/api/v1/dens/{id}/activity/status` | | `model.ActivityStatus`: settings, node defaults, sizes, pause reason, free disk, the estimate of detailed mode, head hash |
| PUT | `/api/v1/dens/{id}/activity/settings` | `model.ActivitySettingsRequest` | `model.ActivityStatus`; writes `activity.mode` and `activity.settings` entries. 400 for bad values. |
| GET | `/api/v1/dens/{id}/activity/export?format=jsonl\|csv&detailed=1` | | the entries oldest first, `Content-Disposition: attachment` |
| GET | `/api/v1/dens/{id}/activity/verify` | | `model.ActivityVerify`: the check of the hash chains |
| POST | `/api/v1/dens/{id}/activity/delete` | `model.ActivityDeleteRequest` `{confirm: <den name>}` | `model.ActivityStatus`. Removes the basic and detailed entries, keeps the log entries, writes `activity.delete`. 400 when `confirm` is not the name. |
| POST | `/api/v1/dens/{id}/activity/events` | `model.ActivityReport` | 204. An action of a hub or relay (`model.ActivityReportActions`): forwards, port links, tags, local recordings, screenshots and downloads. The node adds the actor of the call. |
| GET, PUT | `/api/v1/activity/defaults` | `model.ActivitySettingsRequest` (PUT) | `model.ActivitySettings`: the defaults of new dens |
| DELETE | `/api/v1/dens/{id}/recordings/{rec}` | | 204: deletes the files of every part and forgets the recording. 409 while it runs. |
| GET | `/api/v1/dens/{id}/recordings/{rec}/file?part=1` | | the file of a part (`video/mp4` or `video/webm`), `Range` supported, `Content-Disposition: attachment`. 404 when the file is gone. |
| GET | `/api/v1/dens/{id}/record/stream?format=&fps=&scale=&stream=` | | The encoded video while it is made (chunked, `video/mp4` or `video/webm`), for recordings that a client writes. Header `X-Knoll-Video-Size: WxH` comes with the first frame. It ends when the client closes the request (the bytes so far are a playable file), the den stops, or a stop of its `stream` id. |
| POST | `/api/v1/dens/{id}/record/stream/{stream}/stop` | | 204: the encoder finishes the file, then the stream ends. 404 when no stream has this id. |
| GET | `/api/v1/dens/{id}/record/folders?path=` | | `model.FolderList`: the folders in `path`, which must be inside the default or an allowed folder. Without `path`: the roots. Folders that do not exist yet (the default of the den) show as roots. |
| POST | `/api/v1/dens/{id}/record/folders` | `model.MkdirRequest` `{path}` | `model.FolderEntry`: creates a folder inside the allowed folders (403 outside) |
| GET | `/api/v1/record/folders` | | `model.RecordFolders` `{default, allowed}` |
| PUT | `/api/v1/record/folders` | `model.RecordFolders` (`allowed` only) | `model.RecordFolders`. Each folder must be absolute and exist on the node host; it is saved cleaned, with symlinks resolved. 400 otherwise. |
| POST | `/api/v1/dens/{id}/input` | `model.InputRequest` (`typing` for `type` and `key`: feature `typing`; `motion` for `move`, `click`, `double_click` and `drag`: feature `motion`) | `model.InputResult` (`keys`, `mode`, `duration_ms`; a motion other than `instant` also has `steps`, `steps_per_sec` and `final`); nodes before 0.2.4 answer 204. 400 for bad typing or motion options or an estimated time over 5 minutes, 409 for `shell`. For `fixed` and `human`, the node estimates the real time: for each key but the last, the mean of the larger of the wait and the time that the key takes in the isolation mode of the den, plus the mean waits before rare symbols. A client checks only the mean waits after the keys, which every node version counts. `immediate` counts 12 ms a key. The exec timeout is 30 s plus 1.5 times the real time of the run, at most 10 minutes. A closed request kills the xdotool exec. A motion runs as one `xdotool -` exec: the node reads the display size and the pointer position from it, then writes the path. The human-like mode of `typing` and `motion` has the name `human` (feature `human_input`). See [Versions and upgrades](#versions-and-upgrades) for the old names. |
| GET | `/api/v1/dens/{id}/terminal?cols=&rows=` | WebSocket | binary frames: PTY bytes both ways. Text frame `{"type":"resize","cols":N,"rows":N}` resizes. Shell: `/bin/bash -l` as user `knoll`. |
| GET | `/api/v1/dens/{id}/vnc` | WebSocket | binary frames: raw RFB to the den's VNC server (for noVNC). Desktop only. |
| GET | `/api/v1/dens/{id}/logs?tail=200` | | `text/plain` |
| GET | `/api/v1/dens/{id}/ports` | | `[]model.Port` `{port, protocol, name, http, enabled, connections, created_by, created_at}`: TCP ports, then UDP ports, each ascending. `connections` of a UDP port counts flows ([ports](#ports)) |
| PUT | `/api/v1/dens/{id}/ports/{port}?protocol=` | `model.PortRequest` `{name?, http?, enabled?}` | `model.Port`. A new port starts enabled. Disabling closes its connections at once. `protocol` is `tcp` (default) or `udp` (node feature `udp`). `http: true` on UDP: 400. |
| DELETE | `/api/v1/dens/{id}/ports/{port}?protocol=` | | 204 |
| GET | `/api/v1/dens/{id}/ports/{port}/tunnel?idle=` | WebSocket | One TCP connection: binary frames are bytes; a text frame `{"type":"eof"}` is a half-close. Close codes 4001 port disabled, 4002 idle timeout, 4003 den stopped. 409 when the port is not enabled or the den does not run, 503 when nothing listens. `idle` (node feature `entrances`, 1 to 86400 seconds) replaces the node idle timeout for this connection. |
| GET | `/api/v1/dens/{id}/ports/{port}/udp?idle=` | WebSocket | Node feature `udp`. One UDP flow: each binary message is one datagram (0 to 65507 bytes), both ways. No text messages. `idle` closes the flow after that many idle seconds (1 to 86400; default the node idle timeout). Close codes as the tunnel. 409 when the UDP port is not enabled or the den does not run, 409 `no_udp_relay` without perl and python3 in the den. |
| ANY | `/api/v1/dens/{id}/ports/{port}/http/...` | | HTTP proxy to the app (HTTP ports only), WebSockets included. The app sees `Host: localhost:<port>`. |
| GET | `/api/v1/dens/{id}/listening?protocol=` | | `[]model.ListeningPort` `{port, protocol, address, process}` from `/proc/net/tcp*` in the den. `protocol=all` (node feature `udp`) adds bound UDP sockets from `/proc/net/udp*` |
| GET | `/api/v1/entrances` | | Node feature `entrances`. `[]model.Entrance`: every den entrance of the node that the caller may view. Ids are `be_` + 12 hex. `node` is `""` for a target on this node, else the relay id of the target node. `listen_node` is `""`. |
| GET | `/api/v1/dens/{id}/entrances` | | `[]model.Entrance` whose listen den is `{id}` |
| POST | `/api/v1/dens/{id}/entrances` | `model.EntranceRequest` `{node, den, remote_port, protocol?, bind?, port?, mode?, idle_timeout_sec?, hold?, created_by?}` | 201 `model.Entrance`. `{id}` is the listen den B, `den` the target A. `node` `""`: A is on this node, visible, and in the scope (link) of B. Else `node` is the relay id of the node of A: only through a link with `X-Knoll-Entrance-Grant`, whose value becomes the id. Through a link without the header: 403 "Update the relay to Knoll v0.2.21 for den entrances". Another node without a link: 400 "a den on another node needs the relay". `port` 0: the port of A when free in B, else the next free port (+100); 409 `port_in_use` with `suggested_port`. UDP: 409 until the UDP port of A is enabled. |
| PATCH | `/api/v1/dens/{id}/entrances/{eid}` | `model.EntrancePatch` `{running?, port?, bind?, mode?, idle_timeout_sec?}` | `model.Entrance`. `access` or `route`: 400. |
| DELETE | `/api/v1/dens/{id}/entrances/{eid}` | | 204; 404 when unknown |
| GET | `/api/v1/dens/{id}/entrances/{eid}/hold` | WebSocket | The node sends nothing. The close ends an ephemeral entrance made with `hold`. When the entrance ends in another way, the node closes the WebSocket with status 1000 and the reason "the entrance ended". Without a hold, such an entrance ends 30 s after the create. |
| GET | `/api/v1/engines` | | `[]model.Engine` (always `docker` and `builtin`, with status and allowed actions) |
| POST | `/api/v1/engines/{id}` | `model.EngineActionRequest` | `model.Engine`. `install`, `start`, and a `set_default` that must install or start first, queue a `runtime` job and return at once with the engine and its `job_id`. A `set_default` of a ready engine is instant. `cancel` cancels that job. `builtin` also has `update_gvisor` (a `runtime` job that switches `runsc` to the pinned gVisor release without a Docker restart, see [runtimes](runtimes.md#versions-and-gvisor-updates)) and `set_auto_update` with `auto_update` (the setting `engine_auto_update`); an installed `builtin` reports `versions` and `auto_update`. Only the listed `actions` succeed without extra input (`set_default` with an `endpoint` on `docker` is the exception). |
| GET | `/api/v1/images?engine=` | | `[]model.ImageStatus`, one per den kind, of `engine` (empty: the default engine) |
| POST | `/api/v1/images/{kind}` | `model.ImageActionRequest` `{action: prepare\|cancel\|remove\|dismiss, engine, source: release\|build}` | `model.ImageStatus`. `prepare` queues the jobs and returns at once (status `queued`, with `job_id`). An empty `source` uses the `image_source` setting. `cancel` cancels every job of the image. `dismiss` removes the failed and canceled jobs of the image from `GET /api/v1/jobs` and clears its last error; queued, running and done jobs stay. `remove` also does this. `actions` lists `dismiss` while the image has such a job and none runs or waits. |
| POST | `/api/v1/prepare` | `model.PrepareRequest` `{engine?: {id, resources, make_default}, images: [kinds], source}` | 202 `model.PrepareResponse` `{jobs}` in run order. 400 for an unknown kind, no engine, or source `release` that is not available (the message gives the reason and offers `source build`). 409 when the engine is not supported. |
| GET | `/api/v1/jobs` | | `[]model.Job`: running, then queued in run order, then finished (newest first, kept 1 hour) |
| DELETE | `/api/v1/jobs/{id}` | | `model.Job`. Cancels a queued or running job. 404 unknown id, 409 when it is finished. |
| POST | `/api/v1/jobs/{id}/retry` | | `model.Job`. Queues a failed or canceled job again with the same id. 409 for other states. |
| GET | `/api/v1/links` | | `model.NodeLinks` `{scope, current, links, other_teams}`, cut to the caller (see [Who sees where a node is shared](#who-sees-where-a-node-is-shared)). Served by `internal/server`, not `nodeapi`. |
| POST | `/api/v1/links` | `model.LinkRequest` | `model.NodeLink`. Local: as the hub's `POST /api/v1/links`. Through a link: the owner only, `{code, relay_url?}` only (empty `relay_url`: the relay of that link); the code's creator owns the new link. |
| DELETE | `/api/v1/links/{id}` | | 204. Local: any link. Through a link: the owner only, for that link or the owner's other links on the same relay. Removing the link of the request answers first, then closes it. |
| POST | `/api/v1/upgrade` | `model.UpgradeRequest` `{}` (optional), `{version}` from a client, `{version, from_hub}` from a hub | 202 `model.UpgradeResponse` `{status, job, hub_files}`: one `app_update` job downloads, verifies and installs the newest version of the update channel (a Homebrew formula: `brew upgrade`; a Homebrew cask, feature `upgrade_cask`: the app quits, `brew upgrade --cask`, the app starts again; a `.deb`: the helper without a password), then the process restarts into it (see Versions and upgrades). 409 `manual_update` with `command` for a `.deb` that needs a password, container installations, and a cask without a GitHub token for a private tap (`needs_token`), without a desktop login of its user, without `brew`, or in `knoll serve` of the app's `knoll`; 409 for a development build, a relay host, an update that runs, a runtime job, or no newer version. With `version` alone: a node that knows only an older release checks again first. With `from_hub` (feature `upgrade_files`): when the check of the node fails, the job takes `version` with its files from the hub, and `hub_files` names them (`SHA256SUMS`, `SHA256SUMS.sig`, the release file). Never for Homebrew. |
| PUT | `/api/v1/upgrade/files/{name}?version=` | the file (`?error=` and no body: the hub cannot send it) | 204 after the `app_update` job read the whole file. 409 when no job asks for it in 2 minutes. The job waits 10 minutes for each file, and checks the signature and the checksum with its built-in key. Action `upgrade`. Served by `internal/server`. Feature `upgrade_files`. |
| PUT | `/api/v1/dens/{id}/secrets` | `model.DenSecretsRequest` `{secrets}` | `model.Den`. Replaces the attached secrets; they apply on the next start. Only through a link, with the relay header `X-Knoll-Secrets-Grant` (local: 400). Feature `secrets`. |
| GET | `/api/v1/dens/{id}/clone/source` | | `model.CloneSource` `{den, link_scoped, arch, home_volume, rootfs_bytes, image_bytes, home_bytes, ports, secret_files}`. `home_bytes` -1: unknown. Feature `clone`. |
| POST | `/api/v1/dens/{id}/clone` | `model.CloneRequest` `{node?, engine?, isolation?, name?, resources?, root_fs?: keep\|drop, live?}` | 202 `model.CloneResponse` `{job, clone}`: a `den_clone` job on this node and the clone in state `creating` (another node: id and name only until it is prepared). The source keeps its id, record, ports, entrances, routes, secrets and tags. The clone gets a new id, a new VNC password, the port settings, no forwards, entrances, routes or secrets. `node` `""` or this node's relay id: this node. Another node: only through a link with `X-Knoll-Clone-Grant`; through a link without it: 403 "Update the relay"; a local den: 400 detail `needs_relay`; nil `Config.Clones`: 503. Feature `clone`. |
| POST | `/api/v1/clones/check` | `model.CloneCheckRequest` `{source, request}` | `model.ClonePlan` `{engine, isolation, name, transfer_bytes, downtime_sec, steps, blockers, warnings}`; each problem `model.CloneProblem` `{code, message, kind?, engine?}` with a `model.CloneProblem*` code. Advice only: the clone call checks again. Feature `clone`. |
| POST | `/api/v1/clones` | `model.CloneManifest` | 201 `model.Den` (state `creating`, `clone.role` `target`). Feature `clone`. |
| PUT | `/api/v1/clones/{cid}/sections/{name}` | zstd body (`Content-Type: application/zstd`), `name` `rootfs` or `home`, in that order. The sender compresses the first 4 MiB of each section in memory: below a ratio of 1.05 (the gzip layers of `docker save`, media) it sends the section at the fastest zstd level, else at `SpeedBetterCompression`; the decoder and the SHA-256 check are the same | `model.CloneSection` `{name, bytes, sha256}` of the decoded bytes |
| POST | `/api/v1/clones/{cid}/finish` | `model.CloneFinish` `{sections}` | `model.Den`: the clone runs. 409 `conflict` detail `checksum` when a section differs; the partial clone is removed. |
| GET | `/api/v1/clones/{cid}` | | `model.CloneState` `{id, state: receiving\|finished}`; 404 when unknown or removed |
| DELETE | `/api/v1/clones/{cid}` | | 204: removes the partial clone (record, container, volume, image) |
| GET | `/api/v1/dens/{id}/export?live=true` | | the den archive (`application/zstd`, `Content-Disposition: attachment; filename=<name>.den.tar.zst`; format in [cli.md](cli.md#export-and-import-a-den)). The node copies the den before the first byte: a running den stops for the copy unless `live`. A cut stream aborts the connection. Feature `den_archive`. |
| POST | `/api/v1/imports?name=&runtime=` | den archive (`application/zstd`) | 201 `model.Den` when the den runs. 400 for a bad archive, a wrong SHA-256 or an unknown version, 409 when the image of the archive exists on the runtime; nothing stays. Feature `den_archive`. |

Every `/api/v1/clones/{cid}...` call and `POST /api/v1/clones` need a link, the header `X-Knoll-Clone-Grant` equal to the clone id, and (after `POST /api/v1/clones`) an incoming clone with that id; else 403 "clones into a node come through the relay". The target node removes a partial clone by itself after 10 minutes without a call or a byte, also while a section PUT stays open without bytes (a frozen sender); that PUT then fails. Only a running finish (it starts the clone) holds the clone longer.

The target node trusts the relay, not the source node, for `clone_id`, `source`, `source_node` and `isolation` of the manifest. `isolation` is the isolation of the clone request. When it is empty or `auto`, the target uses its default isolation, and it keeps `runsc` of the source (`den.isolation`) when the engine has it. It never takes `runc` from the source. Every other field gets the checks of a create, else 400: `env` (valid names, no `KNOLL_` prefix), the user labels (`knoll.*` labels never go to the clone), `ports` (as `PUT /api/v1/dens/{id}/ports/{port}`, no port twice), `display`, `image`, `image_ref` (exactly `knoll-clone/<clone id>:<tag>`) and `bytes` (not negative).

Limits of the sections: the target stops a section after `2 × bytes + 1 GiB` decoded bytes, with `bytes` of the manifest (400). Prepare blocks with `disk` when the Knoll folder of the target cannot hold the `rootfs` bytes, in addition to the disk check of the plan.

The `rootfs` section goes to the file `<knoll home>/clones/<clone id>.tar` (mode 0600) before the load. The target loads it only when all of these are true: `manifest.json` has one image, and its only `RepoTags` is `image_ref`. `index.json`, when it is there, has one manifest, and its name annotations name only `image_ref`. `repositories`, when it is there, names only `image_ref`. No entry is outside the archive or under a symbolic link entry, and no entry is a device or another special file. Else the section fails with 400. Without this check, a source node could tag any image of the target engine, for example `knoll/desktop:<version>`. After the load, the target compares the tags of the engine with the tags before the load. A tag other than `image_ref` that moved to an image of the archive, or that is new on one, goes back to its old image or is removed, and the clone fails. The file is deleted after the load, and at the next start after a crash.

The `home` section: every entry must be `knoll` or under `knoll/`, and must not be under a symbolic link entry of the tar (an extract writes through such a link). A hard link must point to an entry under `knoll/`. Devices, FIFOs and other special files fail the clone (400). The target removes the setuid and setgid bits of files and the `security.*` extended attributes (file capabilities). It keeps the target of each symbolic link: the container resolves it, not the host. It keeps the uid and gid of each entry, as a clone on one node does: the user of the source den can give a file any owner in that den already.

Node side of a clone (`internal/runner/clone*.go`): the commit image is `knoll-clone/<clone id>:<12 hex>` (image management ignores it). The clone record keeps the base image in `image` and the commit in the store column `container_image`; the delete of the clone removes that image. The clone container mounts a new `knoll-<clone id>-home` volume with `NoCopy` only when the source mounts one. To another engine or node, the home goes first to a staging volume `knoll-clone-<clone id>-stage` on the source engine, so the source starts again before the transfer. The store table `den_clones` (`id`, `source_id`, `direction` local, out or in, `phase`, `data` JSON) is the journal of each clone job. At start and after each engine reconcile, the runner ends every row that no job of the process owns: it starts the source again when the job stopped it, and removes the partial clone, the staging container and volume, and the commit image. The manifest labels `knoll.clone.from-name` and `knoll.clone.auto-name` tell the target node the source name, and whether it can add `-2`, `-3` to a taken default name. The target node strips them.

Without a ready engine the runner still starts. `GET /api/v1/node` then has `ready: false` and engines with `ready: false`, and creates answer 503 `unavailable` with "No runtime on this node. Set one up in Runtimes." The runner keeps one Docker client per engine that answers. Each den records the engine it runs on (`Den.engine`) and every call on it goes to that engine, whatever the default is. Dens on an engine that does not answer are listed with state `stopped` and an `error` that names the engine; calls on them answer 409 `engine_not_ready`.

Delete when stopped (`Den.delete_on_stop`, node feature `delete_on_stop`, store column `delete_on_stop`): the container of such a den has the restart policy `no` (other dens: `unless-stopped`), so it stays stopped when its main process ends or the engine starts again. PATCH changes the policy of the running container. The container also has the label `knoll.delete-on-stop=true` from its create. A label cannot change on a container, so `knoll.db` is the source of truth; a container adopted after `knoll.db` is lost gets the setting from its restart policy (`no`), and from the label only when the engine does not tell the policy. The runner deletes such a den with the normal delete path (containers, volumes, port connections, entrances, the `knoll.db` row; recordings end and keep their files; the activity log is marked deleted and stays `activity.DeletedKeep`): on a stop call (the answer has `deleted: true`), on a failed creation or a failed start of a restart, on a start call when its container does not run, and in a sweep that finds its container stopped or gone. The sweep runs every 2 s while such a den exists, and in each den list. Reconcile at startup leaves these rows for the sweep. A restart (`POST .../restart`) holds the den lock, so no sweep runs during it. A runner that closes waits for a restart only from the stop to the injection of the secrets. A start or restart that waits for the secrets or until the den is ready ends then with 503, and the den stays. When the start or the injection of a restart uses up its limit, the den gets the state `error` with the reason, and the sweep deletes it when its container does not run. `GET` of a deleted one answers 404 with the reason for 15 minutes. The relay forgets the den (tags, entrances, entrance grants, secret attachments, the quota slot) on a stop answer with `deleted`, and on each poll for every den that a node no longer lists. The relay refuses a create with `delete_on_stop`, PATCH of a den and restart with 409 `needs_upgrade` when the node does not have the feature.

Den ids are 12 lowercase hex characters. Den names are unique per node, `[a-z0-9-]{1,40}`; generated as `<adjective>-<animal>` when empty.

File calls (`files`, `fs/...`) run through exec with POSIX `sh` scripts, because the engine cannot see gVisor files and custom images may have no GNU tools. A listing uses GNU `find -printf` when the image has it, else `stat -c`, else `ls -ldn`. Calls run as the den user (`knoll` in Knoll images, the image user in custom images). `as=root` runs them as root. Paths are absolute and cleaned. A file system permission error is 403 with detail `permission_denied`.

`Den.last_active_at` is the last use of the den: create, start, exec, file read or write, display input, VNC traffic from the client and terminal input. Screenshots and logs do not count. The node writes it to `knoll.db` at most every 10 s for each den, so it is coarse. It is absent until the first use after the upgrade.

Den resources: a zero `cpus` or `memory_mb` in the create request takes the default of the kind. Desktop: 2 CPUs and 4096 MB. Shell: 1 CPU and 2048 MB. A default never exceeds the capacity of the engine of the den. Explicit values above the capacity answer 400 `bad_request`. Capacity comes from the engine (`NCPU` and `MemTotal` of the Docker info). On macOS that is the VM of the engine. On Linux and WSL it is the machine. `disk_free_mb` is the free disk at the engine data root when the engine runs on this machine, else at `$KNOLL_HOME`. Dens created before the defaults keep zero, which means no limit.

## Hub API (local listener and relay listener)

| Method | Path | Response |
|---|---|---|
| GET | `/api/v1/nodes` | `[]model.NodeSummary`. Local hub: the local node first (when the runner is on), then the nodes of every valid profile and team (`profile`, `team_id`, `ref` set). Relay: the nodes of the current team that the caller may view. `dens`, `default_engine`, `engines`, `ready`, `images` and `image_update_mode` are copied from `GET /api/v1/node` (relay: only while the node is online). |
| ANY | `/api/v1/nodes/{ref}/api/v1/...` | Routed to that node's Node API, WebSockets included. On a local hub `ref` is the local node id or `<profile>:<team id>:<node id>` (URL-escaped). On a relay `ref` is the node id. |
| GET | `/api/v1/dens?node=` | `model.DenList` `{dens, errors}`. Each entry is `{den, node_ref, node_id, node_name, profile, team_id, team_name, relay_url, via}`; `den` has `tags`, `created_by` and `allowed` when a relay sent them. Local hub: `GET /api/v1/dens` of every node of `GET /api/v1/nodes`, in parallel, 5 s per node. A den of this node that a link created shows once, through the relay with its team (`via: self`), else from the local list. Relay: the nodes of the current team that the caller may view, each list filtered as in the proxy. An offline node, a timeout or an error adds `{node_ref, node_name, error}` to `errors`; the others still list. `?node=<ref>` keeps one node. |
| GET | `/api/v1/metrics/current?node=` | `model.MetricsList` `{nodes, dens, errors}`: `GET /api/v1/metrics/current` of every node with the `metrics` feature, with the node and dedupe rules of `GET /api/v1/dens`. A node without the feature adds an error with `needs_version`. Relay: each list keeps the dens the caller may view. |
| GET | `/api/v1/me` | `model.Me`. Local hub: `api_features` lists the hub features (`model.HubFeatures`), and `instance` is a random id of the hub process (after 0.3.1). A new `instance` means that the hub restarted and lost its ephemeral forwards. |
| POST | `/api/v1/port-urls` | `model.PortURLRequest` `{node, den, port}` → `model.PortURL` `{url, browser_url, expires_at}`. Relay: needs `use` on the den. |
| ANY | `/p/<token>/...` | The HTTP proxy of the port of the token, no other auth ([ports](ports.md#proxy-urls)). Local hub also: host `p<port>-<token>.localhost`. |
| GET, POST | `/api/v1/teams/{team}/entrances` | Relay feature `routes`. `?den=&kind=&protocol=` → `model.EntranceList` of the relay entrances whose den the caller may view. POST `model.EntranceRequest` (kind `route`, `protocol` tcp, `name` required, `mode` default `ephemeral`) → 201 `model.Entrance` with `ref` `r:<id>`, `url` and the filled `route` options. Needs `forward` and `expose.<who>` on the den (403 `missing_permission`), the mode in the operator list (403 `mode_off`), a routes host (409), and `confirm` = den name for `public` (400). Enables the TCP port on the node when needed. `access.link` shows the secret link one time. Relay feature `relay_ports`: kind `relay_port` (`tcp` or `udp`, Who `public` only, `port` = a port of the operator range or 0 for the lowest free one: 400 outside the range, 409 `port_in_use` with `suggested_port`, 409 `range_full`; `name` default `port-<port>`; needs `expose.port` instead of `expose.<who>` and `confirm`; `url` `tcp://host:port` or `udp://host:port`). Relay feature `connect`: kind `connect` (`tcp` or `udp`, Who `team` or `users`; `url` `knoll connect <team>/<name>`). Relay entrances of kind `relay_port` and `connect` enable a UDP port with `?protocol=udp` (409 when the node has no feature `udp`). |
| GET, PATCH, DELETE | `/api/v1/teams/{team}/entrances/{id}` | `model.Entrance`; `model.EntrancePatch` `{running?, mode?, idle_timeout_sec?, access?, route?, confirm?}` (`access.new_link` makes a new secret); 204. A change of access ends the route sessions. PATCH and DELETE need the same actions as create. |
| GET | `/api/v1/teams/{team}/entrances/{id}/hold` | WebSocket. Keeps an ephemeral entrance: it ends when the last hold closes, or 30 s after create without a hold. The relay sends nothing. |
| GET | `/api/v1/teams/{team}/entrances/{name}/connect` | Relay feature `connect`. WebSocket of `knoll connect`. The entrance has kind `connect`. The caller passes its Who (`team` or `users`), has `connect` on the den and is in the IP allow list. The creator still has `forward` and `expose.team`. One WebSocket is one TCP connection (tunnel protocol) or one UDP flow (one binary message is one datagram). The relay copies each message to the node `/tunnel` or `/udp` of the creator. |
| GET, POST | `/api/v1/entrances`, GET/PATCH/DELETE `/api/v1/entrances/{ref}` | Relay listener side of the entrance list: the relay entrances of the current team, refs `r:<id>`. It takes the same filters as the hub list, `listen_den` included. A local hub lists the routes of every profile team as `r:<profile>:<team>:<id>` and creates them through the relay of the node ref. |
| POST | `/api/v1/route-logins` | `model.RouteLoginRequest` `{entrance, return}` → `model.RouteLoginResponse` `{redirect, name, den, port, team_name}`: a one-time code (10 min) for a route with Who `team` or `users`. 404 for a non-member, 403 when Who `users` does not list the caller. |
| ANY | `/f/<team slug>/<name>/...` | Route address only: the route. On an own address (a host or a port of the route), the host or port names the route and other paths are absolute paths of its app. The main host and the bare domain of a wildcard answer 308 to the address of the route, or 404 without one. Route addresses serve nothing else. See [routes](routes.md). |
| GET | `/api/v1/relay/route-host?domain=<name>` | 200 when the name is a route host of the wildcard routes URL (or its bare domain), else 404. The `ask` endpoint of Caddy on-demand TLS. No auth. |

Local hub only:

| Method | Path | Body / Response |
|---|---|---|
| GET | `/api/v1/settings` | `model.Settings` |
| PUT | `/api/v1/settings` | `model.Settings` → `model.Settings` (saved to `config.json`; applies without a restart) |
| GET | `/api/v1/profiles` | `[]model.Profile` |
| POST | `/api/v1/profiles/login` | `model.ProfileLoginRequest` → `model.ProfileLoginResponse` |
| POST | `/api/v1/profiles/login/poll` | `model.ProfileLoginPollRequest` → `model.ProfileLoginResponse` (428 while pending) |
| POST | `/api/v1/profiles/{name}/use` | → `model.Profile` (makes it current) |
| DELETE | `/api/v1/profiles/{name}` | 204 (logs out on the relay, removes the profile and the links that use it; the dens of these links are deleted). The hub does not ask: the client asks first. It counts the dens with the label `knoll.link` of these links on this node (`GET /api/v1/nodes/{node_id}/api/v1/dens` with the `node_id` of the link), and counts again directly before the call. |
| ANY | `/api/v1/profiles/{name}/relay/api/v1/...` | Passed to that profile's relay with its session (teams, members, rules, billing, tokens…) |
| GET | `/api/v1/links` | `[]model.NodeLink` |
| POST | `/api/v1/links` | `model.LinkRequest` → `model.NodeLink` (registers this node in a team and connects its tunnel) |
| PATCH | `/api/v1/links/{id}` | Hub feature `link_url`. `model.LinkPatch` `{relay_url}` → `model.NodeLink`. Changes the relay URL of a link and keeps its id, node id, node token, owner and dens. The node first makes sure that the new URL is the same relay and team (see [Relay identity check](#relay-identity-check)), then it saves and reconnects the tunnel. The URL that the link has now: no check and no change. 400 for a URL that is not permitted, 404 for an unknown link, 409 when the relay is another one, is too old or does not vouch for the URL, when the link has no team id, when another link has this URL and team, or when the link changed during the check, 429 when the relay got too many attempts, 502 when the URL does not answer. An error changes nothing. The Node API does not have this endpoint, so no relay user can call it. |
| DELETE | `/api/v1/links/{id}` | 204 (unregisters the node from that team; the link's dens are deleted) |
| GET | `/api/v1/agents` | `model.AgentList`: the skills, the `knoll` command of the MCP entries, `auto_update`, and each harness (`found`, `skills`, `mcp`) |
| POST | `/api/v1/agents/{id}/install` | `model.AgentInstallRequest` `{skills, mcp}` (nil = true) → `model.AgentResult` `{changes, list}`. 409 when a config file does not parse or a skill folder is not Knoll's. |
| DELETE | `/api/v1/agents/{id}` | → `model.AgentResult`: deletes the skill folders with the marker (unless another harness that Knoll set up uses the folder) and the `knoll` entry when it is the value Knoll wrote |
| POST | `/api/v1/agents/update` | → `model.AgentResult`: refreshes what Knoll installed (also at each start when `agents_auto_update` is on) |
| GET | `/api/v1/local/forwards` | `[]model.Forward` of the local hub: `{id, node, den, den_name, remote_port, bind, local_port, mode, state, message, connections, bytes_in, bytes_out, created_by, owner_pid, created_at}`. Bytes count since the hub start. |
| POST | `/api/v1/local/forwards` | `model.ForwardRequest` `{node, den, remote_port, protocol?, idle_timeout_sec?, local_port?, bind?, mode?, created_by?, owner_pid?}` → 201 `model.Forward` after the listen works. `local_port` 0: the remote port when free, else the next free port (up to +100). `bind` default `127.0.0.1`, `mode` default `ephemeral`. 409 `port_in_use` with `suggested_port`; 409 for an ephemeral forward of a den that does not run; 403 `missing_permission` (`permission: forward`) without `forward` and `use`; 404 for an unknown den. Enables the node port when needed. `protocol: udp` (hub feature `udp`) listens on a UDP socket: one flow per source address, `idle_timeout_sec` (default 60) closes an idle flow. 409 `needs_upgrade` when the node lacks the feature `udp`. |
| GET | `/api/v1/local/forwards/{id}` | `model.Forward`. 404 for an unknown id, 503 `unavailable` while the hub stops (after 0.3.1). |
| PATCH | `/api/v1/local/forwards/{id}` | `model.ForwardPatch` `{running?, local_port?, bind?, mode?, idle_timeout_sec?}` → `model.Forward`. `local_port` and `bind` change only without a listener (stopped, disabled, error). `idle_timeout_sec` (UDP only, 0 to 86400) changes also while it listens: the forward listens again on the same port, so open flows end. The `entrances` PATCH of a machine ref takes it too. `running: false` removes an ephemeral forward. |
| DELETE | `/api/v1/local/forwards/{id}` | 204: stops the forward and forgets it. Deletes a node port that the forward added when no other forward uses it. |
| GET | `/api/v1/entrances?node=&den=&kind=&protocol=&listen_den=` | Hub feature `entrances`. `model.EntranceList` `{entrances, errors}`: every entrance of the hub, each with an opaque `ref`. Kind `machine` is a local forward (`ref` `m:<id>`, `port` = local port, `protocol` `tcp` or `udp`, `flows`). Kind `den` comes from `GET /api/v1/entrances` of each node with the node feature `entrances` (`ref` `n:<listen node ref>:<id>`, `node` = hub ref of the target node, `listen_node` = hub ref of the listen node, `port` = port in the listen den). The same entrance through the local node and through a relay, or through two profiles of one relay team, shows once (as `GET /api/v1/dens`). A node that fails or is offline adds an entry to `errors`. The filters match exactly; `node` and `den` are the target. `listen_den` keeps only the den entrances that listen in that den, so the hub does not ask the relay. |
| POST | `/api/v1/entrances` | `model.EntranceRequest` → 201 `model.Entrance`. Kind `machine`: the same checks and errors as `POST /api/v1/local/forwards`, `protocol: udp` included. Kind `den`: `node` and `den` are the target A, `listen_node` (`""` = `node`) and `listen_den` (required) the den B. Two different nodes must be relay nodes of one profile and team, else 400 "a den entrance across nodes needs two nodes of the same relay team". 409 `needs_upgrade` without the node feature `entrances` on the listen node, or without the relay feature `entrance_dial` when the listen node is a relay node. The hub enables the port of A with its protocol, then sends `POST /dens/{B}/entrances` to the listen node (`node` `""` on one node, else the relay id of the node of A). Node errors keep `detail`, `suggested_port` and `permission`. No `access`, `route`, `name`, `owner_pid` or `confirm`: 400. Kind `route`: the relay of the profile of `node` makes it. |
| GET, PATCH, DELETE | `/api/v1/entrances/{ref}` | `model.Entrance`; `model.EntrancePatch` `{running?, port?, bind?, mode?, idle_timeout_sec?}` → `model.Entrance`; 204. 400 for a bad ref. For a den ref, the hub reads the list of the listen node to find the listen den, then calls that node. Create and delete of kind `machine` send `entrance.create` and `entrance.remove` to the activity log of nodes with the node feature `entrances`; the node logs its den entrances itself. |
| GET | `/api/v1/local/recordings` | `[]model.Recording` (`where: local`) of this machine, newest first |
| POST | `/api/v1/local/recordings` | `model.LocalRecordingRequest` `{node, den, path?, format, fps, scale, max_duration_sec, max_bytes}` → 201 `model.Recording`. The hub reads `record/stream` of the den (through the relay for relay nodes) and writes the file. It runs until Stop, a limit, the end of the stream or the end of this process. 400 for a path that is not absolute; 409 when the file folder cannot be made. |
| POST | `/api/v1/local/recordings/{id}/stop` | → `model.Recording` after the file is complete |
| DELETE | `/api/v1/local/recordings/{id}` | 204: deletes the file and forgets it. 409 while it runs. |
| POST | `/api/v1/local/recordings/{id}/reveal` | 204: shows the file in the file manager of this machine (Finder, Explorer, the `xdg-open` folder) |
| GET | `/api/v1/local/folders?path=` | `model.FolderList` of this machine: roots are the home folder; `default` is `~/Movies/Knoll` (macOS) or `~/Videos/Knoll` |
| POST | `/api/v1/local/screenshot` | `model.LocalScreenshotRequest` → `model.SavedFile` (PNG on this machine) |
| POST | `/api/v1/local/downloads` | `model.LocalDownloadRequest` → `model.SavedFile`: copies a part of a node recording to this machine |
| POST | `/api/v1/local/file-downloads` | `model.LocalFileDownloadRequest` → `model.SavedFile`: copies one den file, or an archive (`format`, or more than one path), to `path` on this machine. The desktop app uses it, because its webview cannot save a browser download. |
| POST | `/api/v1/local/activity-exports` | `model.LocalActivityExportRequest` → `model.SavedFile`: saves the activity export of a den (`format` jsonl or csv, `detailed`) to `path` on this machine, as `file-downloads` does. |
| POST | `/api/v1/local/den-exports` | `model.LocalDenExportRequest` → `model.SavedFile`: saves the archive of a den (`live` copies a running den without a stop) to `path` on this machine, as `file-downloads` does. |
| POST | `/api/v1/desktop/save-dialog` | Desktop app only (`ExtraHandlers`): `model.SaveDialogRequest` → `model.SaveDialogResponse`. Opens the native save (or folder) dialog. 404 without the desktop app. |
| POST | `/api/v1/desktop/screen-window` | Desktop app only: `{path, title, width, height}`. Opens (or focuses) a native window on the screen route `/dens/<node>/<id>/screen`. 400 for another path. |
| POST | `/api/v1/desktop/screen-window/close` | Desktop app only: `{path}`. Closes the screen window of that path. |
| GET, PUT | `/api/v1/desktop/clipboard` | Desktop app only: `{text}`. The native clipboard as text, for **Sync clipboard** (the webview blocks `navigator.clipboard`). |
| GET | `/api/v1/desktop/cli` | Desktop app only (mounted through `server.Config.ExtraHandlers`): `{"enabled","state","path","target","path_note","message"}`, `state` = `installed`, `removed`, `conflict`, `unsupported`, `error` or `pending`. 404 when `knoll serve` runs without the desktop app. |
| GET | `/api/v1/desktop/start-at-login` | Desktop app only: applies `start_at_login`, then answers `autostart.Status` `{"enabled","state","entry","command","message","open_settings"}`, `state` = `on`, `off`, `approval` (macOS: allow Knoll in Login Items), `user_off` (turned off in Task Manager or the desktop's startup apps), `conflict`, `unsupported`, `error` or `pending`. 404 under `knoll serve`: the UI then disables the switch. |
| POST | `/api/v1/desktop/start-at-login/open-settings` | Desktop app on macOS 13 and later: opens System Settings → General → Login Items (`SMAppService.openSystemSettingsLoginItems`). 204. |
| GET | `/api/v1/updates` | `model.UpdateStatus` (`current`, `latest`, `channel`, `mode`, `state`, `progress`, `notes_md`, `published_at`, `release_url`, `method`, `method_label`, `command`, `detail`, `last_check_at`, `error`, `auth_required`, `needs_password`). 404 when the process has no updater (`server.Config.Updates` nil). |
| POST | `/api/v1/updates/check` | → `model.UpdateStatus` after the check (a failed check is `state: error`, not an HTTP error) |
| GET | `/api/v1/updates/releases` | → `model.LatestReleases` `{stable, beta, checked_at, error}`: the newest version of each channel, read with the update settings of this process (cached 30 minutes, or 2 minutes after an error). A token change clears the cache. 404 without an updater. |
| POST | `/api/v1/updates/apply` | → `model.UpdateStatus` at once (`downloading`; the download is an `app_update` job); then install (`installing`: self, `brew upgrade`, or the `.deb` and system installs through the root helper) and restart. 409 `conflict` for method `none`, a relay host, a development build, and while a `runtime` job runs or waits. See [updates](updates.md). |

## Relay API (relay listener only)

Every team path takes the team id or slug. `403 forbidden` when the caller's role or rules do not allow it. "member+" excludes viewers. Extra error codes: `email_unverified` (403), `slow_down` (429, device polling too fast), `authorization_pending` (428), `access_denied` (403), `expired` (410).

| Method | Path | Body → Response | Who |
|---|---|---|---|
| GET | `/api/v1/relay/info` | → `model.RelayInfo` | anyone |
| POST | `/api/v1/relay/identity` | `model.RelayIdentityRequest` `{team_id, node_id, nonce, url, mac}` → `model.RelayIdentityResponse` `{mac}`. Relay feature `relay_identity`. See [Relay identity check](#relay-identity-check). Rate limited like a login, body limit 8 KiB. 401 `unauthorized` for an unknown team or node and for a wrong `mac` (one answer for all), 409 with detail `url_not_vouched` when the relay does not vouch for `url` | a holder of the node token, which the request proves and never sends |
| POST | `/api/v1/auth/…` | login forms above | |
| GET/POST | `/api/v1/tokens`, DELETE `/api/v1/tokens/{id}` | `model.APITokenRequest` → `model.APIToken` | the user |
| GET/POST | `/api/v1/teams` | `model.CreateTeamRequest` → `model.Team` (creator becomes owner; a new user gets a first team at signup unless an invite was used) | user |
| GET/PATCH/DELETE | `/api/v1/teams/{team}` | `model.UpdateTeamRequest` → `model.Team` | PATCH manager+, DELETE owner |
| GET | `/api/v1/teams/{team}/members` | → `[]model.Member` | member+ (a viewer sees names only) |
| PATCH/DELETE | `/api/v1/teams/{team}/members/{user}` | `model.UpdateMemberRequest` | manager+ (owner changes: owner only; a team always keeps one owner; members may DELETE themselves) |
| GET/POST | `/api/v1/teams/{team}/invites`, DELETE `…/invites/{id}` | `model.InviteRequest` → `model.Invite` | manager+ (inviting as owner: owner only); 403 `quota_exceeded` past `max_members` (pending invites count) |
| GET/POST | `/api/v1/teams/{team}/groups`, PATCH/DELETE `…/groups/{id}` | `model.GroupRequest` → `model.Group` | manager+ |
| GET/POST | `/api/v1/teams/{team}/rules`, PUT/DELETE `…/rules/{id}` | `model.RuleRequest` → `model.Rule` | GET member+, write manager+ |
| POST | `/api/v1/teams/{team}/pairings` | → `model.Pairing` (15 minutes, one use) | manager+ |
| POST | `/api/v1/nodes/register` | `model.RegisterNodeRequest` → `model.RegisterNodeResponse` (`owner_id`) | session with manager+ in `team_id` (the user owns the registration), or a pairing code (the code's creator owns the registration; relays 0.2.3 to 0.2.24 only with `pairing_owner: true`, which nodes always send with a code). A re-registration sets the new owner; 403 `quota_exceeded` past `max_nodes` |
| PATCH | `/api/v1/nodes/{id}` | `model.TagsRequest` → `model.NodeSummary` | `manage` on the node |
| DELETE | `/api/v1/nodes/{id}` | 204 (forgets the node in this team, closes that link's tunnel) | `manage`, or the node token of that registration (a node removing its own link) |
| PATCH | `/api/v1/nodes/{id}/dens/{den}` | `model.TagsRequest` (tags) → `model.Den` | `manage` on the den |
| GET/POST | `/api/v1/teams/{team}/secrets`, GET/PATCH/DELETE `…/secrets/{name}` | `model.SecretCreateRequest` / `model.SecretUpdateRequest` → `model.Secret` | the secret actions, see [Secrets](#secrets) |
| POST | `/api/v1/teams/{team}/secrets/{name}/reveal` | `model.SecretRevealRequest` → `model.SecretValue` | `read` |
| GET | `/api/v1/teams/{team}/secrets/{name}/versions`, POST `…/versions/{version}/restore` | → `[]model.SecretVersion`, `model.Secret` | any action, `write` |
| GET | `/api/v1/teams/{team}/secrets/{name}/access` | → `model.SecretAccess` | any action |
| POST/PUT/DELETE | `/api/v1/teams/{team}/secrets/{name}/rules[/{id}]` | `model.RuleRequest` (resource `secret:<name>`) → `model.Rule` | `manage` on the secret |
| GET | `/api/v1/teams/{team}/secrets/{name}/audit`, `/api/v1/teams/{team}/secrets-audit` | → `[]model.SecretAuditEntry` | `manage` on the secret; manager+ |
| POST | `/api/v1/nodes/{id}/secrets/resolve` | `model.SecretResolveRequest` → `model.SecretResolveResponse` | the node token of that registration |
| POST | `/api/v1/nodes/{id}/entrances/check` | `model.EntranceCheckRequest` `{ids}` → `model.EntranceCheckResponse` `{results: [{id, ok, code?, message?}]}`. Relay feature `entrance_dial`. `ok: false` with code `forbidden` when the creator of the grant may no longer forward ports of the target, `not_found` for an unknown id. The node asks every 15 s for its running granted entrances. | the node token of `{id}` |
| GET | `/api/v1/nodes/{id}/entrances/{eid}/dial?protocol=tcp\|udp&idle=` | WebSocket. Relay feature `entrance_dial`. The relay checks the grant (its listen node must be `{id}`) and the permission, dials `/ports/{port}/tunnel?idle=` or `/udp?idle=` of the target node through its link as the grant user, then copies each message both ways with its type, and passes the close code and reason of the target node. 403 or 404 JSON before the upgrade. | the node token of `{id}` |
| POST | `/api/v1/nodes/{id}/clones/{cid}/prepare` | `model.CloneManifest` → the answer of the target `POST /api/v1/clones`. Relay feature `clone`. The relay checks the clone grant (team, source node `{id}`, the user still has `use` on the source and `create` on the target node) and sets `clone_id`, `source` and `source_node` of the manifest from the grant. On 2xx it records the creating clone (creator = the cloning user, the tags of the source), then releases the reserved den slot. Unknown or expired grant: 404. | the node token of `{id}` |
| PUT | `/api/v1/nodes/{id}/clones/{cid}/sections/{name}` | zstd body, streamed to the target `PUT /api/v1/clones/{cid}/sections/{name}` → `model.CloneSection`. `name` `rootfs` or `home`. No body limit. The relay logs the wire bytes of each section at debug level. | the node token of `{id}` |
| POST | `/api/v1/nodes/{id}/clones/{cid}/finish` | `model.CloneFinish` → the target `POST /api/v1/clones/{cid}/finish`. The relay checks the user again. On 2xx the relay records the cloning user as creator and copies the tags of the source; the grant ends. Only the state stays: later prepare, sections, finish and abort answer 409 (abort never removes a finished clone). | the node token of `{id}` |
| GET | `/api/v1/nodes/{id}/clones/{cid}` | → the target `GET /api/v1/clones/{cid}` (`model.CloneState`), also after finish (a lost finish answer), until the grant expires | the node token of `{id}` |
| POST | `/api/v1/nodes/{id}/clones/{cid}/abort` | → the target `DELETE /api/v1/clones/{cid}`; the grant ends and its slot is released whatever the target answers; on 204 or 404 the relay forgets the clone | the node token of `{id}` |
| GET | `/api/v1/tunnel` | WebSocket, node token → yamux session (node is the yamux **server**; one stream per proxied HTTP/1.1 connection, WebSocket upgrades pass through) | node |
| GET | `/api/v1/teams/{team}/billing` | → `model.BillingInfo` | member+ |
| POST | `/api/v1/teams/{team}/billing/checkout` | `model.CheckoutRequest` → `model.URLResponse` (Stripe Checkout, or a quantity update when a subscription exists) | owner |
| POST | `/api/v1/teams/{team}/billing/portal` | → `model.URLResponse` (Stripe customer portal) | owner |
| POST | `/api/v1/billing/stripe/webhook` | Stripe event (signature checked) → 200 | Stripe |
| GET | `/api/v1/admin/users`, `/admin/teams`, `/admin/nodes`, `/admin/usage` | → `[]model.AdminUser`, `[]model.AdminTeam` (a `Team` with `owners`), `[]model.NodeSummary`, `model.AdminUsage` | relay operator (`--owner-email`) |
| POST | `/api/v1/admin/users` | `model.AdminUserCreateRequest` `{email, name?, team?, role?}` → 201 `model.AdminLoginLink` (user with no password, email verified, one-time `login_link` to `/login/email`, 7 days). Without `team` the user gets an own team. 409 email taken | relay operator |
| GET | `/api/v1/admin/users/{id}` | → `model.AdminUserDetail`: the user, `no_password`, dens created, and each team with `on_delete` = `leave`, `delete` (only member) or `blocked` (last owner, other members) | relay operator |
| PATCH | `/api/v1/admin/users/{id}` | `model.AdminUserRequest` (disable or enable) → `model.AdminUser` | relay operator |
| DELETE | `/api/v1/admin/users/{id}` | 204. Deletes the teams where the user is the only member. 400 for the operator, 409 while a team is `blocked` | relay operator |
| POST | `/api/v1/admin/users/{id}/reset` | → `model.AdminLoginLink`: ends the sessions, clears the password, voids older links. 400 for the caller | relay operator |
| PATCH | `/api/v1/admin/teams/{team}` | `model.AdminTeamRequest` `{name?, entrance_limits?}` → `model.AdminTeam`. `entrance_limits` (relay feature `entrance_limits`): absent keeps the team override, `null` clears it, an object sets it. `AdminTeam.entrance_limits` is the override | relay operator |
| POST | `/api/v1/admin/teams/{team}/owner` | `model.AdminOwnerRequest` `{user}` (id or email) → `model.AdminTeam`. The user becomes owner (joins when needed), the other owners become managers | relay operator |
| DELETE | `/api/v1/admin/teams/{team}` | 204, like the owner delete: links close, nodes unlinked; 409 with an active subscription | relay operator |
| DELETE | `/api/v1/admin/nodes/{team}/{node}` | 204: forgets the registration, closes its tunnel | relay operator |
| GET, PATCH | `/api/v1/admin/entrances` | `model.EntranceSettingsRequest` `{modes?, routes_url?, relay_ports?, limits?}` (`""` = the flag) → `model.EntranceSettings` `{modes, routes_url, routes_url_flag, relay_ports, relay_ports_flag, limits}`. Modes: `team`, `link`, `public`, `port`, `connect`; default `team`, `link`, `connect`. Saved in `relay_settings` (`entrance_modes`, `routes_url`, `relay_ports`, `entrance_limits`). `limits` is the default `model.EntranceLimits` `{bandwidth_bps, connections, requests_per_min}` of the `link` and `public` entrances of each team (0 = no limit) | relay operator |
| GET, PATCH | `/api/v1/admin/settings` | `model.AdminSettingsRequest` `{signup}` (`open`, `invite`, `closed`, or `""` for the flag) → `model.AdminSettings` `{signup, signup_flag, signup_stored, public_url, owner_email, plans}` | relay operator |
| GET | `/api/v1/admin/update` | → `model.UpdateStatus` of the relay host; 404 when the relay does not update itself | relay operator |
| POST | `/api/v1/admin/upgrade` | `model.UpgradeRequest` `{"confirm": true}` (400 without it), with `version` when the client knows a newer release than the last check of the relay host: the host checks again first, and `from_hub` when the hub sends its release files → 202 `model.UpgradeResponse` (`hub_files`). The same upgrade as a node (`update.Manager.Upgrade`): 409 `manual_update` with the reason, `needs_token`, `root_setup` and `command` for the CLI | relay operator |
| PUT | `/api/v1/admin/upgrade/files/{name}?version=` | a release file for the upgrade job of the relay host (`?error=`: the hub cannot send it) → 204. Relay feature `update_token` (an older name: 0.2.25 to 0.2.27 also took a token from the operator) | relay operator |
| GET | `/api/v1/admin/secrets`, `/admin/secrets/audit?team=&secret=&limit=` | → `model.SecretsStoreStatus`, `[]model.SecretAuditEntry` | relay operator |
| POST | `/api/v1/admin/secrets/rotate-key` (`model.ConfirmRequest`), `/migrate` (`model.SecretsMigrateRequest`), `/export` (`model.SecretsBackupRequest` → `model.SecretsBackup`), `/import` (`model.SecretsImportRequest`) | → `model.SecretsStoreStatus` | relay operator |

Signup modes: `open` = anyone; `invite` = only with an invite link (which may create the account); `closed` = invites work only for existing users. The operator email can always sign up. The mode saved with `PATCH /api/v1/admin/settings` (table `relay_settings`, schema 5) wins over `--signup`. Without a saved mode, `--signup` applies. `RelayInfo.signup` is the mode in force. `POST /api/v1/auth/verify-email` with an empty token and a session sends the email again. `Me.no_password` is true for a user without a password (made by the operator, or after a reset). `POST /api/v1/auth/password` then ignores `current`.

Plans: a client shows plan, seat, limit and billing text only when `RelayInfo.plans.enabled` is true. Every team mirrors it: with plans off, `plan.name` is `unlimited` (`model.TeamPlan.On()`).

## Versions and upgrades

- `NodeInfo` and `NodeSummary` have `version`, `api_features` and `update` (the `model.UpdateStatus` of the node without `notes_md`; `latest` is set after a check). Clients compare every node and relay host with `GET /api/v1/updates/releases` of the local hub for its channel (`nextVersion` in `ui/src/lib/fleetUpdates.ts`, one shared poll in `useHubReleases`): the newer of `update.latest` and the hub's version is the update. The node page, the Nodes list, the relay page and its Nodes tab show the chip and **Upgrade** with it. A node without `update.latest` and with the same version as the hub is current (checked by the hub). Without both, the node is unknown, never current. **Upgrade** sends `{version}`: a node or relay host that knows only an older release checks again first (`update.Manager.UpgradeTo`). `RelayInfo` has `api_features` and `latest`. `Me` (relay) has `operator`.
- **Upgrade of a node on the relay host:** `UpdateStatus.restarts` names the system services that run the same binary (method `system`), and `restarts_relay` is true when one of them runs a relay. Such a node upgrades from every place, and the confirm says that the relay restarts too. `relay_host` is true when the node process also runs the relay (`knoll serve --relay-host`). Its node upgrade is the relay upgrade: the relay answers `POST /api/v1/nodes/{id}/api/v1/upgrade` of its own node for the relay operator with the upgrade of `POST /api/v1/admin/upgrade` (caller `ByRelay`), and refuses every upgrade action on that node with 403 for other users. It also leaves `upgrade` out of their `allowed` for that node. A Node API caller of a relay host (`ByNode`) gets 403 that names the relay operator role. `GET /api/v1/admin/update` names the node of the relay process in `node`. The UI and the CLI upgrade such a node through `POST /api/v1/profiles/{name}/relay/api/v1/admin/upgrade`, which older relay hosts also take. A relay host that cannot install by itself sends `machine` (an HMAC of `/etc/machine-id`) and `unit` (its systemd system service) in `GET /api/v1/admin/update`. Nodes send `machine` too. When exactly one node has the same `machine` and `unit` in `restarts`, **Upgrade** of the relay starts the upgrade of that node (see [updates.md](updates.md)).
- **API features** (`internal/model/features.go`, `ui/src/lib/features.ts`): node features `prepare`, `jobs`, `images` (0.2.2), `upgrade` and `ports` (0.2.3: `dens/{id}/ports` and `dens/{id}/listening`), `fs` (0.2.3), `record` (0.2.4: `record/folders`, `dens/{id}/recordings`, `dens/{id}/record/...` and `POST dens/{id}/screenshot`), `secrets` (0.2.4: `CreateDenRequest.secrets`, `dens/{id}/secrets`), `upgrade_files` (0.2.5: `UpgradeRequest.version` and `from_hub`, `UpgradeResponse.hub_files`, `PUT upgrade/files/{name}`); hub features `forwards` (0.2.7: `/api/v1/local/forwards`, in `api_features` of `GET /api/v1/me` on a local hub) and `entrances` (0.2.21: `/api/v1/entrances`); relay features `upgrade` (0.2.3), `secrets` (0.2.4: the secret endpoints) and `manage` (0.2.4: the admin endpoints that change users, teams, nodes and settings, and `GET /admin/users/{id}`), `secrets_admin` (0.2.5), `teams_admin` (0.2.5: `POST /admin/teams`) and `install` (0.2.5: `/install.sh`, `/install.ps1`, `/releases/...`, `GET /relay/install`, `POST /admin/teams/{team}/pairings`). A node or relay older than 0.2.3 sends no list: clients take the features of its version (`model.InferFeatures`); a version that cannot be read counts as 0.2.2. A new endpoint group adds a feature string and its first version in both files. Node feature `udp` and hub feature `udp` (0.2.21): UDP ports and UDP local forwards.
- **Node feature `human_input`** (0.3.2): the mode `human` of `InputRequest.typing` and `InputRequest.motion`. Older nodes know it only as `fuzzy` (typing) and `realistic` (motion). `apiclient.Client.Input` sends the old name to a node without the feature, and always returns `human`. A node with the feature accepts the old name for the same device and answers `human`. The MCP server renames an old name before it checks the arguments, because the tool schemas list only `human`. Help, docs and errors show only `human`.
- **Node feature `activity`** (0.2.15): `dens/{id}/activity...`, `activity/defaults` and `CreateDenRequest.activity`. The Activity tab shows the `Needs Knoll` chip without it.
- **Node feature `clone` and relay feature `clone`** (0.2.29): node `dens/{id}/clone/source`, `POST dens/{id}/clone`, `/api/v1/clones...` and `Den.clone`; relay: the clone grant on `POST dens/{id}/clone` and `/api/v1/nodes/{id}/clones/...`. A clone to another node needs both nodes and the relay with `clone`.
- **Relay feature `relay_identity` and hub feature `link_url`** (0.3.2): `POST /api/v1/relay/identity` of a relay, and `PATCH /api/v1/links/{id}` of a local hub. A node refuses to move a link to a relay without `relay_identity`, and never sends the node token instead.
- **Clients never call an endpoint that the node lacks.** The UI hides the control and shows a chip `Needs Knoll vX` with **Upgrade** (when the node has `upgrade` and the caller has the action), or the advice to update on that machine. The Go client (CLI, MCP) turns a 404 `no such endpoint` of a gated path into a `needs_upgrade` error that names the needed version and `knoll node upgrade <node>` or `knoll update`.
- **Restart after an upgrade:** `knoll serve` in a terminal starts the new binary in the same process (exec). Under systemd, when the unit has `Restart=always` or `Restart=on-failure`, it exits with code 75 and systemd starts the new binary. Under launchd it runs `launchctl kickstart -k`. A service without such a policy stays on the old version: `update.command` names the restart. The desktop app relaunches, also a Homebrew cask (Knoll 0.2.24 and newer). A Homebrew formula restarts into the `opt` link of the new formula, a `.deb` into the same path. A `.deb` that needs a password and container installations answer `manual_update` with the command.
- **Release files from the hub:** a node that cannot read the releases (no GitHub token for the GitHub limit or a private fork, no network access to GitHub) upgrades with the files of the hub. On `POST /api/v1/nodes/{ref}/api/v1/upgrade` of a relay node, the local hub reads `GET /api/v1/node` of the node. When the node has no `update.latest` or an `update.error`, the hub picks the newest version of the node's channel (`Releases.Latest`), reads and checks its signed `SHA256SUMS` (`Releases.Files`), and sends `{version, from_hub: true}`. The node runs its own check first (`update.Manager.UpgradeFrom`). Only when it fails does the node use a `update.FilesRelease` whose `Source.Files` reads from the hub's `PUT /api/v1/upgrade/files/{name}`. The hub downloads the file with its own token into `$KNOLL_HOME/release-files/<version>/`, checks the checksum and sends the files in the background through the relay. The node checks the signature and the checksums with its built-in key, so trust never depends on the hub, and the hub's token never leaves the hub. Cost: relay bandwidth for each upgrade, and the hub must stay online until the job has the files. A Homebrew node always downloads itself (it needs its own token: `PUT /api/v1/upgrade/token`). Nodes of 0.2.4 and older ignore the new fields.
- **Upgrade of all:** `GET /api/v1/updates/all/plan`, `POST /api/v1/updates/all` (with `confirm`), `GET /api/v1/updates/all`, `POST /api/v1/updates/all/cancel` and `POST /api/v1/updates/all/retry` (hub feature `upgrade_all`). The hub plans from its node list, the relays of its profiles (`GET /api/v1/admin/update` for the operator) and its own update status, then sends each target the request of its **Upgrade** button through itself: nodes three at a time, then relay hosts one at a time, then this machine. It follows each target until it runs the new version (20 minutes at most), and keeps the run in `$KNOLL_HOME/updates/upgrade-all.json`, so the new process shows the end of the run after this machine restarts.
- **Relay host:** checks for updates on the schedule, but never installs one on its own (no auto mode, no **Update now**). Only the operator's `POST /api/v1/admin/upgrade` installs it, with the same steps, refusals and release files as a node. A GitHub token never goes to it from another machine: it has its own (`update_token` in its `config.json`, or `KNOLL_RELEASE_TOKEN`). A container (`KNOLL_CONTAINER=1` in the image, `/.dockerenv` or `/run/.containerenv`) answers the pull command. A node that is also the relay host upgrades as the relay, for the operator only (see above).

## Teams, permissions and plans

- A user can be in many teams. Nodes belong to a team (one link = one team). A node may have links to many teams and many relays.
- **Den scope on a node:** a den created through a link carries the label `knoll.link=<link id>` and is listed and reachable only through that link. Dens created locally (no link) are visible only on the local hub. The node's tunnel server sets the scope from the link, never from a request header.
- **The relay keeps den metadata** (`den_meta`: node, den, team, creator, tags), records the creator on create, adds `tags`, `created_by` and `allowed` to den responses, and drops dens the caller may not view from lists.
- **Permission check** for every proxied call, from this table (unknown paths need `manage`):

| Node API call | Action |
|---|---|
| `GET /api/v1/node`, `GET /api/v1/engines`, `GET /api/v1/dens` (then filtered per den) | `view` on the node |
| `POST /api/v1/dens` | `create` on the node, then the plan's den limit |
| `POST /api/v1/imports` | `create` on the node, then the plan's den limit, as a create |
| `GET /dens/{id}/export` | `manage` on the den |
| `GET /dens/{id}`, `/screenshot`, `/logs`, `/ports`, `/listening` | `view` on the den |
| `POST /dens/{id}/screenshot`, every `/dens/{id}/recordings...` and `/dens/{id}/record/...` call | `use` on the den |
| `GET /dens/{id}/activity`, `/activity/status`, `/activity/verify`, `/activity/export` | `view` on the den; with any `detailed` query parameter `manage` |
| `PUT /dens/{id}/activity/settings`, `POST /dens/{id}/activity/delete` | `manage` on the den |
| `POST /dens/{id}/activity/events` | `use` on the den |
| `GET /api/v1/activity/defaults` / `PUT /api/v1/activity/defaults` | `view` / `manage` on the node |
| `GET /api/v1/record/folders` | `view` on the node |
| `PUT /api/v1/record/folders` | `manage` on the node |
| `GET /dens/{id}/vnc` | `use` → full control. Only `view` → the relay drops the client's RFB input messages (KeyEvent, PointerEvent, ClientCutText) after the handshake. |
| `POST /dens/{id}/start`, `/stop`, `/exec`, `/input`, `GET`/`PUT /files`, `GET /terminal`, any `/ports/{port}/http/...`, every `/fs/...` call | `use` on the den |
| `PUT`/`DELETE /ports/{port}`, `GET /ports/{port}/tunnel`, `GET /ports/{port}/udp` | `forward` on the den (`use` gives it, unless a rule denies `forward`) |
| `GET /api/v1/entrances` (then cut to the entrances the caller may view) | `view` on the node |
| `GET /dens/{id}/entrances` | `view` on the den |
| `POST /dens/{id}/entrances` | `forward` on the den `{id}` and on the target den (`node`, `den` of the body; same team, visible). The listen node needs the node feature `entrances` (else 409), a UDP target node the feature `udp`. The relay stores a grant (table `den_entrance_grants`, schema 8), sets `node` of the body to `""` or the target node id, and sends `X-Knoll-Entrance-Grant` (client copies of every `X-Knoll-*` header are dropped) |
| `PATCH`, `DELETE /dens/{id}/entrances/{eid}`, `GET .../{eid}/hold` | `forward` on the den. A delete removes the grant after a 2xx or 404 of the node. |
| Relay route create, change, delete, and every route request (as the creator) | `forward` and `expose.team` (Who `team`, `users`), `expose.link` or `expose.public` on the den |
| Relay port create, change, delete, and every connection or flow (as the creator) | `forward` and `expose.port` on the den (D4) |
| `knoll connect` (each connection or flow) | `connect` on the den for the caller (default: whoever has `view`), and `forward` and `expose.team` for the creator |
| `GET`/`PUT /files` and `/fs/...` with an `as` query parameter (`as=root`) | `manage` on the den |
| `DELETE /dens/{id}` | `delete` on the den |
| `GET /api/v1/images`, `GET /api/v1/jobs` | `view` on the node |
| `POST /api/v1/engines/{id}`, `POST /api/v1/images/{kind}`, `POST /api/v1/prepare`, `DELETE /api/v1/jobs/{id}`, `POST /api/v1/jobs/{id}/retry` | `manage` on the node |
| `GET /api/v1/links` (then cut by the node) | `view` on the node |
| `POST /api/v1/links`, `DELETE /api/v1/links/{id}` | `view` on the node, and the caller owns the registration (`nodes.registered_by`). A registration without an owner (before schema 3): owner or manager of the team, and the node checks its own `owner_id`. |
| `POST /api/v1/upgrade` | `upgrade` on the node (owners and managers; members only through a rule or the member defaults; `manage` does not include it) |
| `GET /dens/{id}/clone/source` | `view` on the den |
| `POST /dens/{id}/clone` | `use` on the den, and `create` on the target node (`node` of the body; same team, else 400 `other_team`), then the plan's den limit (one slot reserved). Another node: both nodes need the node feature `clone` (else 409). The relay keeps an in-memory clone grant (2 h after its last use; no table), sets `node` of the body to the target node id, and sends `X-Knoll-Clone-Grant` = the clone id (client copies of every `X-Knoll-*` header are dropped). |
| `POST /api/v1/clones/check` | `create` on the node. Not a create: no slot is reserved. |
| Other `/api/v1/clones...` calls | `manage` on the node; the node also needs the clone grant header |
| `PUT /dens/{id}/secrets`, and `POST /api/v1/dens` with `secrets` | `manage` on the den (create: `create` on the node), plus `use` on each attached secret |

- **Evaluation:** owner or manager → allowed. Else take the rules whose subject matches the caller (user, any of their groups, their role, `everyone`) and whose resource matches. Node actions match `node:<id>`, `node-tag:<tag>` and `nodes:*`. Den actions match `den:<node>/<id>`, `den-tag:<tag>` and `dens:*`. A matching deny → denied. A matching allow → allowed. Else the defaults: member → `member_node_actions` on nodes, `member_den_actions` on the dens of others, and every den action except `expose.public` and `expose.port` on dens they created; viewer → `view`. `connect`: a matching rule on `connect` decides, else the answer for `view`. A den action also needs `view` on its node. `forward`: a matching rule on `forward` decides, else the answer for `use` (so `use` gives `forward` unless a rule denies it).
- **Package `internal/authz`** is the pure engine: `Decide(in Input) bool` and `Allowed(in Input) []string` over the team defaults, the caller (id, role, groups), the resource (kind, node id, den id, tags, creator) and the rules. No I/O.
- **Plans** (only with `--plans on`): a team with 0 paid seats has the free limits. With S paid seats, effective seats E = S + free seats, and the limits are E × the seat limits. Example with the defaults: S = 1 → E = 3 → 3 members, 30 nodes, 300 dens. Members count with pending invites. Going over a limit is refused with `quota_exceeded`. Nothing that exists is deleted when a plan shrinks: new creates are refused until usage is under the limit. With `--plans off` every `TeamPlan.name` is `unlimited`.
- **Billing** (package `internal/billing`): a Stripe subscription with one per-seat monthly price, `quantity` = paid seats. Checkout and portal sessions. Webhook events `checkout.session.completed`, `customer.subscription.created|updated|deleted` and `invoice.payment_failed` update `paid_seats` and `billing_status`. `past_due` keeps the paid limits for 7 days, then the free limits apply. Interface for the relay: `Provider{ Checkout, Portal, HandleWebhook }` with a callback `SetTeamBilling(teamID, seats, status, customerID, subscriptionID)`.

### Who sees where a node is shared

The relay stores the owner of each registration (`nodes.registered_by`, schema 3): the user of the session that registered it, the creator of the pairing code, and the relay operator for the host's own node. Registrations from before schema 3 have none, and so do code registrations on a relay older than 0.2.25 from a node older than 0.2.25 (it did not send `pairing_owner`). Such a registration gets an owner when the node registers again: with a new pairing code (its creator) or with a profile (its user). The link keeps its id and its dens. Through a link without an owner, the owner-only answers (403) tell how. The node stores the owner of each link as `owner_id` in `config.json` (from `RegisterNodeResponse.owner_id`, else the user of the profile that made the link).

The node answers `GET /api/v1/links` itself. It reads the link from the tunnel, never from a header. Through a link it trusts only the `X-Knoll-*` headers, which the relay sets on every proxied call and drops from the client's request.

| Caller | `scope` | Answer |
|---|---|---|
| Local hub (no link scope) | `full` | every link with profile names, all removable |
| Through a link, `X-Knoll-User` = the link's `owner_id` or `X-Knoll-Link-Owner` | `full` | every link (team, relay, state) without profile names; `can_remove` on the link of the request and the owner's links on the same relay |
| Through a link, `X-Knoll-Role` owner or manager | `team` | `current` and `other_teams` only |
| Anyone else, or no user | `none` | nothing |

`PATCH /api/v1/links/{id}` exists only on the local hub. Through a link, nobody can change the relay URL of a link.

Share flow of an owner: the client makes a pairing code in the target team with the owner's session on the target relay (`POST /api/v1/teams/{team}/pairings`, manager+ there), then calls the node's `POST /api/v1/links` with `{code, relay_url}` through the current link. The owner made the code, so the owner owns the new link too. A relay user never uses the profiles of the machine. On a local hub, a target relay needs a profile there; in a browser on a relay, only that relay's teams are offered.

## Secrets

User guide: [secrets](secrets.md). Packages: `internal/secrets` (envelope crypto, the master key stores, `Manager`), `internal/relay` (`secrets*.go`), `internal/runner` (`secrets.go`).

- **Crypto:** each secret version has a random data key. AES-256-GCM seals the value with it, and the master key wraps the data key, also with AES-256-GCM. The additional data of both is the team id, the secret id and the version, so a moved ciphertext does not open. The master key ring (`secrets.Keyring`: current key id plus keys) lives in one store (`--secrets-store`). `relay.db` (schema 4) keeps `secrets`, `secret_versions` (key id, wrapped key, nonce, ciphertext), `secret_audit` and `den_secrets` (grant id, team, node, den, refs, `attached_by`).
- **Off until a store works:** `secrets.NewManager` never fails. Health `ok`, `locked` (the `file` store waits for the passphrase that an operator types; the relay keeps it only in memory), `missing_key` (the store has no key but `relay.db` has secrets: no new key, import a backup), `error` or `off`. Every team secret endpoint answers 503 while it is not `ok`. `RelayInfo.secrets.enabled` is public; `store`, `health` and `detail` only for the operator.
- **Rotate:** a new key joins the ring, the ring with both keys is saved, every wrapped key is rewrapped in one transaction, then the ring with only the new key is saved. **Use (store change):** save in the new store, load and compare, store the choice in `relay_settings` (`secrets_store`, `secrets_passphrase_file`; it replaces `--secrets-store`), switch, then delete from the old store. A failed commit undoes the save. Without a loaded ring, the new store opens like a start. `secrets.Probe` checks each store without side effects for `GET /api/v1/admin/secrets/stores`. A non-root `systemd-creds` relay before systemd 256 uses the wrap credential `knoll-relay-wrap` (root makes it one time, the unit loads it with `LoadCredentialEncrypted=`) to seal `secrets.key.wrapped`.
- **Permissions:** resource kind `secret`, resources `secret:<name>`, `secret:*`, `secret-tag:<tag>`, actions `list`, `use`, `read`, `write`, `delete`, `manage`. Member default `member_secret_actions` (nil = `list, use`), viewer nothing, owner and manager everything. Any action shows the name. The relay checks every call. Rule changes on secret resources go to the audit.
- **Attach:** the relay checks `use` on each ref of a den create or `PUT /dens/{id}/secrets`, stores the refs and `attached_by` under a random grant id, and sends `X-Knoll-Secrets-Grant` to the node (it drops a client copy like every `X-Knoll-*` header). The node stores the refs, the grant and `secrets_by`, never values. A local den cannot have secrets.
- **Start:** before the container starts, the node calls `POST /api/v1/nodes/{id}/secrets/resolve` with its node token (the relay host's own node: `Relay.ResolveLocal`). The relay takes the refs of the grant, checks that `attached_by` still has `use` on each secret, and answers the values (audit `use`, or `use_denied` with a 403 that names the secret and the person). The node starts the container, writes the values as root through exec stdin into the `/run/knoll` tmpfs (`secrets/<file>` 0400 and `secrets.env` 0400, owned by the den user; `/dev/shm` for dens created before the tmpfs), adds a `profile.d` hook and a guarded `bash.bashrc` line, and zeroes its copies. A resolve failure does not start the container (a create goes to `error`). A restart gets the values before the stop, so a resolve failure does not stop a container that runs. An injection failure stops the container again, but not a container that ran before a start call. After a restart of the node or the engine, reconcile checks each running den with secrets and injects them again when they are missing. It tries for 5 minutes, then sets the den error `secrets were not injected: <reason>` and the den stays running.
- **Use in a running den:** `POST /dens/{id}/secrets/use` (route `use` on the den, `SecretUse`). The relay checks `use` on the secret like an attach, keeps a one-time in-memory grant (2 min, bound to team, node, den, user, secret, action and the cleaned file path) and sends it in `X-Knoll-Secret-Use`. The node calls `POST /api/v1/nodes/{id}/secrets/use` with its node token (host node: `Relay.UseLocal`). The relay takes the grant, checks `use` again for the caller and answers the current version (audit `use_clipboard`, `use_file`, `use_type` or `use_denied`). The node writes the value through exec stdin: a file (0600, owner the den user, delete-after by inode), `xclip -selection clipboard` as the display user with the VNC `SendCutText` off for the set (clear-after by hash), or fixed typing through `Input`. Node feature `secret_use` (0.2.12).
- **TOTP secrets:** a version has a `kind` (`plain` or `totp`, schema 6 adds `secret_versions.kind` and `totp`, the public JSON of `model.TOTPInfo`). The relay parses an otpauth URI or a base32 seed (`internal/totp`) and seals the normalized URI. The relay makes the codes (RFC 6238): `POST …/secrets/{name}/otp` (needs `use`, audit `otp_show`) and the use grant with `value: otp` (default). With fewer than 3 s left, the relay waits for the next period. The resolve answer has `kind` and `expires_in`, and the node clears or deletes a code at its expiry. An attach at start gives the URI. A clock check compares the relay clock with the HTTP `Date` of the release source (`SecretsStoreStatus.clock`).

### Relay routes

Routes (`internal/relay/routes.go`, `entrances.go`, user guide: [routes](routes.md)) live in the relay only, so they need no node change and work with every node that has `ports`. `relay.db` schema 7 adds the table `entrances` (persistent entrances; ephemeral ones live in memory). Route addresses are never the UI origin (D1): the relay UI keeps its session in `localStorage`, and an app on the UI origin could read it. Each route also gets its own origin (`routes_origin.go`): `routesSpec` reads the three forms of the routes URL. A wildcard gives the host label `<name>--<team>` (`re-<id>` when it does not fit one DNS label). A port range gives each route a port, stored in `entrances.relay_port` (unique with the relay ports), and the relay listens on the range (`routePortSet`, the port of the listener names the route). The shared form serves routes only while `teams` has one row. On a port, cookies of the host go to every port, so the session cookie is `knoll_route_<id>` with `Path=/`, app cookies stay under the route path (`cookieUnder`), service workers get 403, and a new route on a port sends `Clear-Site-Data: "cache", "storage"` once (cookie `knoll_port_<port>`). `server.routesSplit` serves route addresses with `Relay.RoutesHandler` only.

Each request: find the route by team slug and name (404 "This app is off" when stopped or expired), refuse a request of another route (`foreignRequest`: route hosts and ports are one site, so `Sec-Fetch-Site: same-site` gets 403 unless it is a `GET`/`HEAD` navigation; a route with a sign-in also refuses `cross-site`, and a WebSocket or POST with a foreign `Origin` when the browser sends no Fetch Metadata), check the operator mode, check the creator (enabled member with `forward` and `expose.<who>`, else 403 and state `error`), check the Who (route cookie `knoll_route`, path-scoped on the shared origin, or `knoll_route_<id>` on an own origin, host-only, `HttpOnly`, `SameSite=Lax`, in memory, 24 h idle and 30 days max; or `?knoll_link=`, whose SHA-256 the relay keeps), check the IP allow list, then proxy. The transport of a route dials `ws://node/api/v1/dens/{id}/ports/{port}/tunnel?idle=<sec>` over the node link as the creator (`apiclient.DialPortURL`), with TLS on top for an `https` origin. The relay drops the route cookie and `knoll_link` before the app, rewrites the path (strip prefix, add prefix, RE2 rewrites in order), `Location` and `Set-Cookie`, and applies the header changes (`routes_rewrite.go`).

Absolute paths (`routes_fallback.go`): the catch-all of `RoutesHandler` takes a path outside `/f/`. A same-origin `Referer` under `/f/<team>/<name>/`, else the cookie `knoll_fallback` (`Path=/`, a route session that a page view of the route sets), names the route; the answer is a 307 to the path under the route, so the normal checks and the path-scoped app cookies apply. A WebSocket cannot follow a redirect: with a same-origin `Origin`, it goes to the app as the session of the cookie, which must be a session of that route. `Sec-Fetch-Site` cross-site or same-site, a foreign `Referer`, `strip_prefix: false` and `path_fallback: false` give 404. The one-click **Relay** link of the UI is a route made with `quick: true` (`routes_quick.go`): Who link, name `<den>-<port>`, `access.idle_expiry_sec` 86400 (each request moves `expires_at`, at most one write per hour). The relay stores `entrances.quick` on it (schema 10). A second quick call of the same user for the same den and port gives that route a new link. A route without the flag is never reused or changed by a quick call, also a link route with an idle expiry that the user made, and a quick route from before schema 10.


## Profiles and links (clients and nodes)

- `profiles.json` holds any number of profiles (relay URL + user + session + default team). `--profile` (or `KNOLL_PROFILE`) picks one, else the current one. The CLI, `knoll mcp`, the local hub and the desktop app all read the same file through `internal/profiles` (owned by the CLI slice; the hub reads it again on each request): `Open`, `List`, `Get`, `Current`, `Put`, `Use`, `Remove`, `Rename`, `ValidName`, `DefaultName`. Profile names may contain `:`; node refs are parsed from the right.
- Node links (`config.json` key `links`) are separate from profiles: a profile can create a link, a pairing code needs no profile, and removing a profile removes only the links it created. Linking the same team on the same relay again renews the node token and keeps the link id (and its dens). Dens of a link removed while no server ran are deleted on the next start. A phase-1 `config.json` (`relay_mode`, `relay_url`, `relay_session`, `node_token`, …) is migrated on start: a connected node becomes one link (its dens move to that link), its session one profile, `relay_mode: host` becomes `relay_host` (its dens move to the in-process link `host`).
- Target of a CLI command: `--url`/`--token` if given, else a running local hub (it sees all profiles), else the selected profile's relay directly.

### Relay identity check

`PATCH /api/v1/links/{id}` (`knoll link set-url`) changes the relay URL of a link. The node token is a credential, so the node sends it to the new URL only after that URL proves that it is the same relay. Code: `internal/tunnel/identity.go` (both sides of the protocol), `internal/relay/identity.go`, `moveLink` in `internal/server/links.go`.

1. The node normalizes the URL (`tunnel.NormalizeRelayURL`: lowercase scheme and host, no default port, no trailing slash, no query, no user name). Only the letters A to Z change to lowercase, so a host with other letters stays another host. Two URLs with the same normalized form dial the same host, port and path. The node dials exactly this URL and saves it.
2. The node reads `GET /api/v1/relay/info` of the new URL without a credential. A relay without the feature `relay_identity` is refused.
3. The node sends `{team_id, node_id, nonce, url, mac}` to `POST /api/v1/relay/identity`. `nonce` is 32 random bytes. `mac` is an HMAC-SHA256 with the key SHA-256(node token), which the relay stores as `nodes.token_hash`. The relay and the node never send the token or this key.
4. The relay finds the registration by team and node, and compares `mac` in constant time. An unknown team, an unknown node and a wrong `mac` give the same 401.
5. The relay answers with its own `mac` over the same fields, only when it vouches for `url`: `url` equals its `--public-url` (both normalized), or `url` is a loopback URL with an empty path. It never reads the `Host` header or `X-Forwarded-*` for this. Else it answers 409 `url_not_vouched`. Without this rule, a server at another URL could forward the challenge to the real relay and give its answer as its own.
6. The node compares the answer in constant time, and then saves.

The node refuses a loopback URL with a path (400) before the first request.

The message of each HMAC is the label (`knoll relay identity v1 node` or `knoll relay identity v1 relay`), `team_id`, `node_id`, `nonce` and `url`, each with its length before it as 4 bytes, big-endian. The label keeps a node message from being a relay answer.

The check follows no redirect, takes at most 10 seconds and reads at most 256 KiB of each answer. A 5xx, a 429 and an answer that is not complete give an error that says to try again. The save runs under the lock of `config.json`, and only when the relay URL, team, node id and node token of the link are the same as before the check. A link without `owner_id` gets the owner that `linkOwner` finds before the move, because `linkOwner` compares the URL of the profile with the URL of the link. Then the save clears `profile` of the link, unless the URL of that profile is the new URL. So `DELETE /api/v1/profiles/{name}` of a profile that stays at the old URL does not delete the moved link.

`POST /api/v1/links` with a profile answers 409 before it registers the node, when the node has a link to the same team and only at another URL. A new registration renews the node token, so the first link would lose its access. The comparison uses normalized URLs, and another spelling of the URL renews the link. A pairing code names its team only after the registration, so with a code the node saves a second link and the first one loses its access. A link is never found by its team id alone, because the relay chooses that id.

## CLI distribution

- One binary `knoll` is the CLI and the full app: `knoll serve` makes any machine, with or without a desktop, a host. `knoll mcp` serves MCP over stdio with the same client code and profiles as the CLI.
- Standalone install: `scripts/install.sh` (macOS, Linux: `~/.local/bin`, or `/usr/local/bin` with `--system`) and `scripts/install.ps1` (Windows: `%LOCALAPPDATA%\Knoll\bin`, added to the user PATH), from a release archive or a local file (`--from-file`), checksum-verified. Release base: `KNOLL_RELEASE_BASE` (default the GitHub releases of the repo) with `<base>/download/v<version>/` and `<base>/latest/download/`; `KNOLL_RELEASE_TOKEN` for a private repo.
- Updates: `knoll update`, the desktop app and `knoll serve` install signed releases (`SHA256SUMS.sig`, ed25519, key in `internal/update/release_pub.key`). How each packaging updates (app bundle swap, setup `/S /RELAUNCH`, AppImage replace, `brew upgrade` after a signature check, the `.deb` through `knoll-update-helper` and polkit, service restart): [updates](updates.md).
- The desktop apps ship `knoll` and keep it on the PATH when `install_cli` is on (default on): macOS symlinks `~/.local/bin/knoll` (or `/usr/local/bin` when writable) to the copy inside `Knoll.app`. Linux packages install `/usr/bin/knoll`, and the AppImage links `~/.local/bin/knoll`. Windows copies it to `%LOCALAPPDATA%\Knoll\bin` and adds that to the user PATH. The app never replaces a `knoll` that it did not install.
- The desktop apps start at login when `start_at_login` is on (default off; `desktop/internal/autostart`, applied in the status loop next to `install_cli`, idempotent, never over an entry the app did not write). macOS 13 and later: `SMAppService.mainApp`; status `requiresApproval` shows **Open Login Items**. macOS 11 and 12: `~/Library/LaunchAgents/com.mburakdonmez.knoll.login.plist` (`knoll serve` of `install.sh` uses `com.mburakdonmez.knoll.serve`). Windows: `HKCU\…\Run` value `Knoll` = `"<exe>" --background`; an odd first byte of `…\Explorer\StartupApproved\Run\Knoll` (Task Manager turned it off) is reported as `user_off` and kept. Linux: `$XDG_CONFIG_HOME/autostart/knoll.desktop` (marked `X-Knoll-Managed=true`, `TryExec`), `Exec=` `$APPIMAGE` or `/usr/bin/knoll-desktop` with `--background`; `Hidden=true` or `X-GNOME-Autostart-enabled=false` is `user_off`. `--background` keeps the window hidden (tray and notch only); SMAppService passes no arguments, so on macOS the window waits for `NSApplicationDidFinishLaunching` and stays hidden when the first Apple event carries `keyAELaunchedAsLogInItem`. A second start with `--background` does not show the window of the running app; an update relaunch drops the flag.

## License

Apache-2.0 (`LICENSE`, `NOTICE`). Any redistribution, also commercial, must keep the license and the `NOTICE` attribution. Third-party licenses, the source list of the images and the checks: [licenses](licenses.md).

## Engines (the UI calls them "runtimes")

An engine is where dens run. Every node offers two options, and every engine that answers is usable at the same time. The user picks the **default** engine during onboarding or later on the Runtimes page, and can pick the engine of each den at create. The default is saved as `default_engine` in `config.json`. Without a saved default, the first engine that answers is the default (`docker`, then `builtin`). Changing the default does not touch existing dens.

| Id | Name in UI | What it is |
|---|---|---|
| `docker` | Docker | An existing Docker-compatible engine: `DOCKER_HOST`, the current docker context, then the usual sockets (`/var/run/docker.sock`, `~/.docker/run/docker.sock`, `~/.orbstack/run/docker.sock`, `~/.colima/default/docker.sock`, `~/.rd/docker.sock`, Windows `npipe:////./pipe/docker_engine`). Status `not_found` with `detail` and `help` when nothing answers. Isolations: what the engine offers (`runc`, plus `runsc` when installed there). |
| `builtin` | Built-in (gVisor) | An engine that Knoll installs and runs itself, so the user needs no Docker. Isolations: `runsc` (default) and `runc`. Data under `$KNOLL_HOME/engine/`. |

Built-in engine per OS:

| OS | How |
|---|---|
| macOS 13+ (Apple silicon and Intel) | A small Linux VM (Debian 13) on Apple Virtualization.framework (`vz`), managed through Lima 2.2.1 (`limactl`, Apache-2.0, downloaded on first install, checksum-verified into `$KNOLL_HOME/engine/bin`, own `LIMA_HOME`, no host mounts). The VM runs Docker Engine with `runsc`. Its Docker socket is forwarded to `$KNOLL_HOME/engine/docker.sock`. Only TCP ports 41000–48999 are forwarded to the Mac. Instance name `knoll`. |
| Linux | Static Docker Engine and gVisor `runsc` are downloaded into `$KNOLL_HOME/engine/images`. The root helper (`engine.setup`) copies the archives, checks them against the built-in checksums and unpacks them root-owned to `/opt/knoll-engine/bin` (a root service never runs user-writable files). System service `knoll-engine.service` on `/run/knoll-engine.sock` (group `knoll`), `--iptables=false`, own bridge `knoll0` (`10.213.0.0/16`), own nftables table `knoll_engine`, own data root `/var/lib/knoll-engine`. With firewalld, its subnet joins the trusted zone while it runs. A polkit rule lets the user start and stop it. Install, remove, the daemon config and a start without the polkit rule go through the root helper (set up once; see [security](security.md#the-root-helper)). Other engines on the host are not touched. |
| Windows 10/11 | A WSL2 distribution `knoll-engine` built from Alpine with Docker Engine and `runsc`, cut off from Windows (no drive mounts, no Windows interop). dockerd listens on `127.0.0.1:23750` with mutual TLS (certs in `$KNOLL_HOME/engine/tls`, exposed through `TLSDir()`). Bridge `knollwsl0` (`10.215.0.0/16`). A hidden `wsl.exe` process keeps it running. Needs WSL2 (`wsl --install` when missing). |

Go interface (engine slice):

```go
// internal/engine
type Manager interface {
	Info(ctx context.Context) model.Engine                       // never blocks on long work
	Do(ctx context.Context, req model.EngineActionRequest) error // install/start/stop/remove; long work runs in the background
	DockerHost(ctx context.Context) (string, error)              // endpoint when running
}
func NewBuiltin(home string) Manager // per-OS; on an unsupported OS Info reports status "unsupported"
```

The runner owns the `docker` option itself (detection and `refresh`), asks the builtin `Manager` for its endpoint, and keeps one Docker backend per engine that answers. Stopping an engine stops only its own dens. No change needs a restart.

Engine contract (`model.Engine`):

- `default`: the default engine. `recommended`: a first-choice hint, set only while the node has no default engine, and never on the default. `dens`: the den counts on that engine.
- `actions`: one UI button per action. `docker` lists `set_default` only while a Docker engine answers. The default engine never lists `set_default`. `builtin` lists `cancel` and `remove` while `installing` or `starting`, and nothing while `stopping`. `job_id`: the queued or running `runtime` job of the engine.
- `progress`: `steps` lists every step of the action when it starts (downloads with `bytes_total` from the pinned sizes). `weight` is the share of a step in percent, from its expected time (downloads at 10 MB/s). `percent` adds the done weights and the parts of the active steps. `bytes_done`/`bytes_total` add all downloads. `bytes_per_sec` is the speed over the last 5 s, and `eta_sec` the time the downloads still need. After a failed action, status `error` keeps `progress` with the `failed` step.
- `requirements`: `{kind: os|arch|cpu|memory|disk|other, label, met}`, checked on the node. `met` is null when the node cannot tell.
- `help`: `{kind: link|action|command, label, url | engine+action | command}`. The `docker` card gets the download pages of the Docker engines of the OS, commands, and "Use Built-in" while `builtin` lists `set_default`.
- `resources`: the VM size of `builtin` on macOS (what it runs with, or would use). Absent where the engine shares the host. `host`: the CPUs, memory and free disk of the machine. Requested resources must fit `host` (400 otherwise).

Built-in engine work: downloads run three at a time, resume from `.part` files with HTTP range requests, and verify the pinned SHA-256/SHA-512 before use. `cancel` stops the downloads and the provisioning through the context, then cleans up: after an install it deletes a half-made VM (macOS) or the half-unpacked files and keeps the downloads, after a start it stops the engine. The status goes back to `not_installed` or `stopped`. `runsc` runs with `--platform=systrap --overlay2=none --allow-suid` (as `deploy/dind`). Knoll checks these arguments once when it finds the engine running, and after a start, a `set_default` or a `refresh`. It rewrites the `runsc` arguments of an older `daemon.json`. When `GET /info` shows other `runtimeArgs`, it sends SIGHUP to dockerd (`runtimes` reload live, containers keep running) and reads `/info` again. When the reload does not take, dockerd restarts only when no container runs. Else the next start of the engine applies them. The time of the change is the engine time of the reload, else the modification time of `daemon.json`. A running `runsc` den of the built-in engine whose container started before that time gets `restart_needed`.

## Onboarding and desktop app

- No modal dialog at start. When `Settings.onboarded` is false, the UI shows a first-run stepper. 1) **Runtime**: the engine picker below (install or start, or Skip). 2) **Images**: one checkbox per den image (Desktop and Shell, both on, with their sizes) and the source choice; **Prepare** queues the jobs (`POST /api/v1/prepare`) and shows them. 3) **Relay**: relay accounts (profiles), team links and the "Host a relay here" switch. 4) **Done**. Each stage has Back and Skip, so a relay-only user can skip Runtime and Images. Finishing or skipping the last stage sets `onboarded`.
- **Source choice**: wherever images are prepared (onboarding, node Preparation, create dialog), the default is "Download (276 MB)" from `download_bytes`. The other option is "Build locally (~4 min)", from `build_secs` when known. When `available_sources` lacks `release`, the UI shows `release_detail` and offers Build. The user must click it: the UI never builds on its own.
- **Jobs side panel**: a header button with a badge (running plus queued jobs over every node) opens a panel on the right. The open state is kept in `localStorage`. The panel groups jobs by node: running jobs on top (a segmented bar from `progress.steps` by weight, one line of numbers `Step N/M · line` or MB done of total · speed · time left, and Cancel), then queued jobs (Cancel), then recent finished and failed jobs (the error and Retry). It polls `/api/v1/nodes/{ref}/api/v1/jobs` of each online node: every 1 s while a job runs, else every 5 s. Cancel and Retry show only with `manage` in the node `allowed` (the local node: always). Engine cards, image rows, the create dialog and onboarding show job progress (`engine.job_id`, `image.job_id`) with the same row component.
- Nodes page: a compact table with one line for each node, like the Dens table: name with an OS icon, state, team, version, runtimes and isolations as icons with tooltips, dens, usage bars, tags (a pencil button opens the tag editor) and actions. It has filters (search, team, state, tag) in the query string, and groups by team by default. A node without a ready engine shows a "No runtime" chip. An online node with `ready: false` shows a **Not prepared** chip with a **Prepare** button (`manage`). A node with outdated images in mode `ask` shows an "Image update" chip. An offline node of a relay has **Remove** (`manage`). The Relays page is a table of the same kind: one line for each relay. Below 900 px each row of both tables is a card, with the CSS of the Dens table (`.compact-table`).
- Node page: a chip row with `Runtime name · engine version` for each ready engine (default marked), and a **Preparation** section: one row per runtime and per den image (status, size, Prepare, Remove, Cancel), **Prepare everything**, and the image source select (local node). An outdated row shows "Update available" and **Update**. In mode `ask` a banner "Den images have an update" offers **Update all**. In mode `off` the row only shows "Outdated", with Update still in the row.
- Create dialog: a runtime select (ready engines, default first) and an isolation select of that engine. It shows the image status of the kind on that engine. When the image is missing, it offers Download or Build inline, with the job progress. Create is on when the image is ready or outdated.
- Settings → Updates: below the app update mode, **Image updates: Auto / Ask / Off** (default Ask) and **Image source: Download / Build locally**.
- Engine picker: one card per engine with name, status badge, a short subtitle and the allowed actions as buttons. Requirements show as chips (green, red, grey). A `docker` card that is not found shows "Not running", a toggle for the raw `detail` (monospace, with a copy button), the `help` items as buttons (download links, copy-able commands, "Use Built-in") and a gear icon for a custom endpoint. Busy engines show a segmented bar (one part per step, width by `weight`) with one line of numbers (MB, speed, time left) and a cancel button. Every failed action shows its error on its card. Each running card shows a **Default** badge or a **Make default** button, and Start/Stop where the engine allows it (Stop warns when dens run on it). The `recommended` badge shows only while no engine is the default.
- The desktop app opens the UI and nothing else at start.
- Notch view (macOS desktop app, `Settings.notch_view`, default off). Collapsed: a black pill exactly as high as the MacBook notch, flush with it, that extends right of the notch only as far as the count of running dens and a small den glyph need. On hover it grows down and lists the running dens, last used (`last_active_at`) first, at most `notch_max_items` (default 5), then a "+N" row that opens the Dens page. Each row: name, node, state dot, a live thumbnail for desktop dens (`notch_previews`, refreshed every 3 s while open) and Open, Stop, Restart, Delete (with a confirm in the row). Footer: New den, Open Knoll, Settings and the active jobs count. On Macs without a notch the pill is as high as the menu bar, top-center under it. The panel takes the keyboard only while the delete confirm is open. A settings change applies at once.

## Den images

The Dockerfiles of the den images are embedded in the binary (`images/`). Tags: `knoll/desktop:<image version>` and `knoll/shell:<image version>`; the image version is a hash of the embedded files (`go run ./images/build -version`). Each engine has its own images.

**No hidden work.** Nothing downloads or builds an image unless the user asks for it, or sets the image update mode to `auto`. A create of a kind with no version of its image on the engine answers 409 `image_missing`. The user prepares images in onboarding, on the node page, in the create dialog, with `knoll image prepare` or `knoll node prepare`, or with the MCP tool `prepare_node`. Every prepare is a set of node jobs with progress, and each job can be canceled.

| Source | What happens |
|---|---|
| `release` (default) | Two jobs. `image_download` (title `Download Desktop image`): the runner reads the images release `images-<image version>` from the update source (GitHub releases, or `KNOLL_UPDATE_BASE`; the optional update token) and checks the ed25519 signature of its `SHA256SUMS`. When that release does not exist (HTTP 404), it reads the release of its own version, which has the images up to 0.2.7. It downloads the manifest `knoll-images-<image version>.json` and the tarball `knoll-image-<kind>-<image version>-linux-<arch>.tar.zst` into `$KNOLL_HOME/images/<file>.part` (resumed with HTTP range requests on retry) and checks the SHA-256. Then `image_load` (title `Load Desktop image`, after the download) streams the file into `docker load`, checks the tag, and deletes the file. |
| `build` | One job `image_build` (title `Build Desktop image`): the engine builds the embedded Dockerfile (classic builder; it pulls `ubuntu:24.04` and runs apt). |

The tarball is a `docker save` archive compressed with zstd: every supported engine reads it ([releasing](releasing.md#den-images)). The manifest lists each file with its `size` (download bytes) and `image_size` (bytes on the engine). When the release is not available (offline, the GitHub limit for requests without a token, a private fork without a token, a development build, no images release and no images in the release of the version), `available_sources` lacks `release` and `release_detail` says why. The UI and the CLI then offer `build`. Nothing falls back silently.

Cancel and failure:
- Download: cancel deletes the `.part`, so nothing stays. A failure keeps the `.part` for a retry. A file with a wrong checksum fails the job and is deleted, and nothing is loaded.
- Load: cancel or failure removes the half-loaded image. The file stays only after a failure.
- Build: cancel or failure removes what the build made: the target tag, each image that did not exist before the build and that no container uses (untagged intermediates, and a base image that this build pulled), and leftover intermediate containers.

After a successful prepare, older versions of that kind on that engine are removed when no den uses them. `remove` deletes every version that no den uses. A custom `image` in a create request is the user's explicit request: it is pulled on create, with `progress` on the den. After a prepare, no create needs the network: Knoll never pulls its own images.

Build progress: after the first `Step 1/M` line, `progress.steps` has one step per Dockerfile step (ids `"1"` to `"M"`, label = the short instruction). The weights come from the step times of the previous build of the same version on that engine, else they are equal. `step` is `Step N/M · <instruction>`, plus ` · <layer line>` while base layers download, with `bytes_done`, `bytes_total` and `bytes_per_sec`. `eta_sec` comes from the previous build of the same version on that engine (0 when unknown). After a successful build, `$KNOLL_HOME/build-times.json` keeps `{"<engine>/<kind>/<version>": {"secs": N, "steps": [...]}}`. `ImageStatus.build_secs` reads it.

Image row states (`ImageStatus.status`): `missing`, `queued`, `downloading`, `loading`, `building` (with `job_id` and the job `progress`), `ready`, `outdated`, and `error` after a failed job until the next prepare. `cancel` cancels every job of the image.

**Outdated images and image update modes.** An image is `outdated` when the current version tag is missing but an older `knoll/<kind>:*` is on the engine. A create then uses the newest older tag, and `NodeInfo.ready` counts the image as usable. The setting `image_update_mode` decides what happens after an app update:

| Mode | What happens |
|---|---|
| `auto` | When an engine is ready (runner start, and each time an engine connects) and the app version differs from the one in `$KNOLL_HOME/image-updates.json` (`{"<engine>": "<app version>"}`) for that engine, the runner queues a prepare with the `image_source` setting for each outdated kind, then records the version. With source `release` and no release available, it queues nothing and records nothing, so the next start tries again. |
| `ask` (default) | Nothing is queued. The UI offers **Update** and **Update all**. |
| `off` | Nothing is queued. The UI only shows the status. |

`POST /api/v1/prepare` queues a `runtime` job when the engine must be installed, started or made the default (`set_default` of a ready engine is instant). Then, for each requested kind that is not ready, it queues download and load, or build, all after the `runtime` job.

Desktop image contract:
- Ubuntu 24.04, user `knoll` (uid 1000, passwordless sudo), home `/home/knoll`.
- `Xvnc :1` (TigerVNC) on TCP 5900 with `VncAuth`, password from env `KNOLL_VNC_PASSWORD`, geometry from `KNOLL_DISPLAY` (default `1280x800`), XFCE session, `DISPLAY=:1`.
- `xdotool`, `scrot`, `xclip`, AT-SPI enabled, Firefox ESR or Chromium, fonts.
- Works under `runsc` (gVisor) and `runc`.
- Firefox runs with its security sandbox on: the image sets no `MOZ_DISABLE_*_SANDBOX` env, so Firefox shows no "security sandbox is disabled" bar. Under `runsc`, seccomp-bpf and user namespaces work, and each child process (content, RDD, GMP, socket, utility) gets its own seccomp filter and user namespace. Under `runc`, seccomp-bpf works, and the default Docker seccomp profile blocks `unshare(CLONE_NEWUSER)`. Firefox then runs without the namespace layer and still shows no warning. Knoll does not add `CAP_SYS_ADMIN` or loosen the seccomp profile for it.

Shell image contract: Ubuntu 24.04, user `knoll`, `bash`, `curl`, `git`, `python3`, `sudo`, `ca-certificates`.

Ports: the runner publishes container port 5900 of desktop dens on `127.0.0.1:0` (random host port) and dials that port for `/vnc`. This works on Linux engines and on Docker Desktop.

## Ports

Forwarded ports (`internal/runner/ports.go`, user guide: [ports](ports.md)) publish nothing. `backend.Forward` runs a relay process in the container through exec (perl, else python3, socat, nc, bash) that connects to `127.0.0.1:<port>`, then `::1`. The exec stream carries the bytes, so it works on every engine and isolation, through the Lima and WSL VMs, and for loopback listeners. The store table `den_ports` keeps the ports of each den (deleted with the den). The runner counts open connections per port and closes them on disable, stop, delete and after `--port-idle-timeout` (env `KNOLL_PORT_IDLE_TIMEOUT`, default 1h, `off`). `Den.ports` lists the enabled ports. Local forwards (`internal/forward`, `internal/hub/forwards.go`) live in the local hub: it listens on `<bind>:<local port>` and pipes each connection to the den port, in the process for the local node, else through a tunnel to the relay with the profile session. Persistent forwards are saved in `$KNOLL_HOME/forwards.json` and start with the hub. Ephemeral forwards end on stop, hub stop or when `owner_pid` ends. A forward of a stopped den or an unreachable node waits and retries every 3 s. A disable on the node moves it to `disabled`. `knoll den forward` and the MCP tool `forward_port` use the hub API; without a hub the CLI listens itself. Port tokens (`internal/portlink`) live in memory, one per user, den and port, and expire after 24 h without use.

`knoll den forward` keeps its ephemeral forwards over a restart of the hub (`cmd/knoll/forward_session.go`). The command remembers the `Me.instance` that made each forward. A 404 of a forward with another `Me.instance` is a restart: the command makes the forward again with the values of its last read. A 404 with the same `instance` is a removal by a user. A hub without `instance` (0.3.1 and older) counts as restarted only after an outage that the command saw. Before a create, the command looks for a forward with its `owner_pid`, ports, protocol and bind address, so a lost answer makes no duplicate. Then it reads the den: a disabled port or the state `error` ends the command, because a create enables the port. A den entrance needs no `instance`: when it ends, the node closes its hold with status 1000 ("the entrance ended"), and the hub and the relay pass this close on. A 404 after any other end of the hold is a cut, and the command makes the entrance again.

UDP ports (node feature `udp`, hub feature `udp`) use the store table `den_udp_ports`. It has its own key, so `den_ports` keeps the key `(den_id, port)` that a rolled back node needs. `backend.ForwardUDP` runs perl or python3 in the container (`backend.ErrNoUDPRelay` without both). The exec stream carries frames `[u16 big-endian length][payload]` both ways, because a byte stream loses datagram boundaries. The program sends to `127.0.0.1:<port>` and changes one time to `::1` after a refusal. The runner tracks each flow like a connection, with its own idle timeout. The hub (`forward.UDPRelay`) keeps one flow per source address; the CLI fallback uses the same code.

Den entrances (node feature `entrances`, relay feature `entrance_dial`, user guide: [den entrances](ports.md#den-entrances)) open a port of den A inside den B. The node of B runs them (`internal/runner/entrances.go`); the store table `den_entrances` keeps the persistent ones, and runner memory the ephemeral ones. `backend.Listen` runs a listener program in B as root (perl, else python3, argv `<bind> <port> <tcp|udp> <dir>`, status `knoll-lsn ok|err|norelay` on stderr). TCP: for each connection the program makes a unix socket `<dir>/<n>` (folder `/run/knoll-lsn/<id>` mode 0700, else `/tmp/knoll-lsn-<id>`; socket mode 0600) and prints `a <n> <peer host> <peer port>`; the node connects to it with `backend.ForwardUnix` within 30 s, so each connection has its own exec stream. UDP: one stream with frames `[u8 type][u32 flow][u16 len][payload]` (1 new flow, 2 datagram, 3 forget). A target on the same node is `runner.OpenPort` or `OpenUDP` of A. A target on another node goes through `GET /api/v1/nodes/{id}/entrances/{eid}/dial` of the relay with the node token. For each granted entrance the node calls `POST /api/v1/nodes/{id}/entrances/check` every 15 s: `ok: false` stops it (state `error`), no answer keeps it running. The local hub lists them, and creates them through the Node API of the listen node (`internal/hub/entrances_den.go`).

The relay grants each den entrance that goes through it (`internal/relay/entrance_grants.go`). `relay.db` schema 8 adds the table `den_entrance_grants` (id, team, listen node and den, target node, den, port and protocol, user). An older relay does not start on schema 8, as for schemas 5 to 7. Forgetting a den deletes its grants.

## Recording

Screenshots and screen recordings of desktop dens. User guide: [recording](recording.md). Code: `internal/recording` (VNC client, encoder arguments, file rules, the local hub's recordings), `internal/runner/record.go` (node recordings).

- **One encoder, on the node.** The runner connects to the den's VNC server (as `/vnc` does, so every engine and isolation works), keeps the framebuffer, and sends a frame to `ffmpeg` when the screen changed (at most `fps` a second, at least one a second). `ffmpeg` runs in a helper container from the newest `knoll/desktop` image of the den's engine (label `knoll.recorder=<node id>`, no network, the den's isolation, 2 CPUs, 1 GB). Frames get wall-clock times and `ffmpeg` makes a constant frame rate, so the video lasts as long as the recording. Nothing runs in the den, so custom images work too. A Desktop image without `ffmpeg` (older than 0.2.4) answers 409 with the advice to update the Desktop image.
- **Formats:** `mp4` (default): H.264 (`libx264 -preset veryfast -crf 30`, keyframe every 2 s) in fragmented MP4. `webm`: VP9 realtime. The writer writes whole MP4 boxes only, so a file that a crash cut is still playable up to its last fragment; on start the runner cuts a broken tail off. No audio: den desktops have no audio source.
- **Node recordings** run as a `recording` job, independent of any client. They end on Stop, on the limits (`max_duration_sec`, `max_bytes`), when the den stops or is deleted, and when the stream breaks. `knoll.db` keeps them (table `recordings`). When the runner stops while a recording runs, the part ends cleanly; the next start continues in a new part `<name>.part2.<ext>` while the den runs. `Den.recording` is true while one runs.
- **Folders:** a node writes only into its default folder `$KNOLL_HOME/recordings` (each den: `<default>/<den name>`) and the `record_folders` of `config.json` (`PUT /api/v1/record/folders`, `manage` on the node). Paths are absolute and cleaned; symlinks are resolved before the check. Files belong to the user of the node service. A file name never replaces a file: `-1`, `-2` … are added.
- **Local recordings** are written by the user's local hub: it reads `record/stream` and writes the file on this machine. They survive the browser and the CLI, not the local Knoll process (`stop_reason: restart`). `$KNOLL_HOME/local-recordings.json` keeps the list.
- Screenshots stay `scrot` in the den (PNG). `GET /screenshot` keeps `view` (thumbnails); saving on the node needs `use`.

## Activity log

User guide: [activity](activity.md). Code: `internal/activity` (store, chains, retention, the terminal and display capture), `internal/runner/actlog.go` (system entries, scope), `internal/nodeapi/activity.go` (the endpoints, the caller of each request, the entries of each action).

- **Store:** `$KNOLL_HOME/activity.db` (SQLite, WAL), apart from `knoll.db`, so the input of detailed mode never waits for den state writes. One writer goroutine writes queued entries in batches. `Add` never blocks a detailed entry: when the queue (8192) is full, the entry is dropped and counted. A basic entry waits up to 1 s.
- **Compression:** the columns that the filters and the chains use stay plain (`den`, `seq`, `chain`, `cseq`, `ts`, `grp`, `action`, `actor`, `session`, `hash`). The writer compresses the JSON body of each entry with zstd (`github.com/klauspost/compress`, pure Go) and an embedded dictionary (`internal/activity/zstd-2.dict`, 4.8 KB, trained on the entries of scripted sessions with the test names removed). `events.fmt` is the format of each row: `0` plain JSON (rows of older nodes, and bodies that zstd does not make smaller), `2` zstd with dictionary 2. A new dictionary gets the next number, and the old ones stay, so old rows always read. The hashes are over the plain JSON, so compression does not change Verify. A damaged row fails its zstd checksum: reads and exports return "activity entry N: the compressed entry is damaged", and Verify reports that entry. The text search decodes in SQL with the function `knoll_activity_body(fmt, body)`. Blocks of entries (one for each session and 10 s or 60 s) were measured too: on the same sessions they saved only 0.4 MB per hour more of desktop use and 0.2 of terminal use, because `display.input` is already one entry for each second. Blocks would need retention, queries and Verify that split blocks, so each entry has its own row.
- **Caller:** `nodeapi` puts an `activity.Caller` in each request context. Through a link it reads the relay headers (`X-Knoll-User`, `-User-Email`, `-Token-Name`, `-Client-IP`, `-Request-Id`, `-Relay`). A local request is `local` with the remote address. `X-Knoll-Client` and `X-Knoll-Agent` (cleaned) name the program, else the `User-Agent` does. A call that answers `not_found` writes nothing.
- **Entries:** each handler writes one entry with its result (`ok`, `error`, `denied` for 403). The runner writes the entries without a caller (`node`): the end of a creation, state changes that reconcile or a list finds, secrets injection, node upgrades. Terminal and VNC sessions write `open` and `close`, and in detailed mode `terminal.input` lines and `display.input` batches (at most 1 s or 200 items; moves coalesced per 100 ms). The VNC tap parses a copy of the client RFB stream (RFC 6143, security None and VNC authentication). An unknown message stops the capture of that connection (`activity.capture`), never the connection.
- **Chains:** three SHA-256 chains for each den (basic, detailed, log). `hash = sha256(prev_hash + "\n" + body)`, the genesis is `sha256("knoll-activity\0<den>\0<chain>")`. Retention, the caps and **Delete log** remove only a prefix of a chain. The chain keeps the anchor (the hash of the last removed entry), and an `activity.pruned` or `activity.delete` entry of the log chain records all anchors. Verify walks each chain from its anchor to its head.
- **Limits:** retention and caps for each den (defaults 30 days / 50 MB basic, 7 days / 1024 MB detailed; node defaults in the `meta` table). Housekeeping runs every 10 minutes and after writes: basic over its cap loses its oldest entries down to 90 %. Detailed at its cap pauses (`cap_reached`) until it is below 90 %. Free disk under 5 % (checked every minute) pauses detailed logging (`disk_low`). A deleted den keeps its log 7 days. Size of an entry: the stored (compressed) body, the hash and 200 bytes of measured SQLite overhead.
- **Relay:** the relay keeps no log. It sends the identity headers with each proxied call, and it reports tag changes (`den.tags`) and port links (`port_link.create`) to the node with `POST activity/events`. The local hub reports forwards, port links, local recordings, local screenshots and local file downloads in the same way, only to nodes with the feature.
- **Den entrances:** the node writes `entrance.create`, `entrance.start`, `entrance.stop`, `entrance.remove`, `entrance.access` and `entrance.error` (group `ports`) in the log of the listen den, and in the log of the target den when it is on the same node. The report actions `entrance.requests` and `entrance.connections` (group `ports`) are kept only in detailed mode (`model.ActivityDetailedReports`), as the reports of the group `input`. A node in basic mode drops them.

## Node jobs

Every long task of a node is a job in one queue per node (`internal/jobs`). `knoll serve` makes one queue with the node id and gives it to the runner and the update manager.

| Kind | Heavy | Engine, target | Title |
|---|---|---|---|
| `runtime` | yes | engine id, the action | `Install Built-in runtime`, `Start Built-in runtime`, `Set up Built-in runtime` |
| `image_download` | no | engine id, kind | `Download Desktop image` |
| `image_load` | yes | engine id, kind | `Load Desktop image` |
| `image_build` | yes | engine id, kind | `Build Desktop image` |
| `recording` | no | the den's engine, the recording id (`den_id` set) | `Record <den>`. Runs until the recording ends; `progress` has `elapsed_sec` and `bytes_done`. Cancel stops it like Stop (the job ends `done`). No retry. |
| `app_update` | no | none, version | `Download Knoll 0.3.0` (auto mode and `.deb`), `Update Knoll to 0.3.0` (download, install and restart: **Update now** and remote upgrades) |
| `den_clone` | only when it loads an image into another engine of the node | the target engine, the clone id (`den_id` = the source) | `Clone <name> to <clone name>` (+ ` on <engine name>`). The source node runs it. Steps, in this order (`ClonePlan.steps` and `progress.steps` use the same ids): same node `stop`, `commit`, `home`, `start-source`, `image` (other engine only), `create`, `cleanup`; other node `stop`, `commit`, `home`, `start-source`, `prepare`, `send-image`, `send-home`, `finish`, `cleanup` (the target node creates and starts the clone inside `finish`). `stop` and `start-source` only for a stop copy of a running source, `commit` and `send-image` only for `root_fs: keep`, `home` and `send-home` only with a home volume. Warning codes of a plan: `model.CloneWarn*`. A cancel or a failure removes the partial clone and starts the source again when the job stopped it. No retry. |

- The queue is FIFO. A heavy job starts only when no heavy job of the same engine runs and no earlier heavy job of that engine waits. A job with dependencies starts when they are `done`. A dependency that fails makes the job fail ("<dependency title> failed"). A dependency that is canceled cancels the job.
- States: `queued`, `running`, `done`, `failed` (with `error`), `canceled`. `actions`: `cancel` while queued or running, `retry` when failed or canceled, none when done.
- Cancel: a queued job is canceled at once. A running job gets its context canceled, and the call waits until the job stops and cleans up. A finished job answers 409.
- Retry: the same id goes back to the end of the queue, with error, progress and times cleared. Jobs that failed or were canceled because of it are queued again after it.
- A second request for the same work (same kind, engine and target) while it is queued or running returns that job.
- The list keeps finished jobs for 1 hour. An engine `cancel` cancels its `runtime` job. A job cancel of `app_update` stops the download: the update state goes back to `available`, with no error. The update manager is busy while a `runtime` job runs or waits.

## Platforms

| Host | Engine | Isolation |
|---|---|---|
| Linux (incl. WSL2 with Docker Engine) | docker | `runsc` when installed in the engine, else `runc` |
| macOS | docker (Docker Desktop, OrbStack, Colima, Rancher Desktop) | `runc`. The engine `hints` recommend the built-in runtime for gVisor. |
| Windows | Docker Desktop | `runc`. The engine `hints` recommend the built-in runtime for gVisor. |
| any supported OS | builtin | `runsc` (default) and `runc` |
