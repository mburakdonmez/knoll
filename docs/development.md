# Development

This page tells you how to build Knoll, run it from source, and test a change. Read [CONTRIBUTING.md](../CONTRIBUTING.md) before you send a change, and [Architecture](ARCHITECTURE.md) before you change an interface.

## Tools

| Tool | Version | For |
|---|---|---|
| Go | 1.26 or later | The `knoll` binary and the desktop app |
| [Bun](https://bun.sh) | 1.4 or later | The web UI. Use Bun only. Do not use npm, yarn, pnpm or Node.js. |
| Docker | any recent | Optional: a runtime for dens, and the compose deploys |
| C toolchain | | Only for `make desktop`: Xcode command line tools on macOS, `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` on Linux |

## Repository layout

| Path | Content |
|---|---|
| `cmd/knoll` | The CLI commands (cobra). `main.go` has the root command. |
| `internal/model` | The JSON types of every API |
| `internal/runner`, `internal/backend`, `internal/store`, `internal/nodeapi` | Den lifecycle, Docker backend, SQLite store, the node HTTP API |
| `internal/engine` | The built-in runtime for each OS (Lima VM, Linux service, WSL2 distribution) |
| `internal/hub`, `internal/server` | The local hub and the `knoll serve` process |
| `internal/relay`, `internal/tunnel` | The relay and the node tunnel |
| `internal/authz` | The permission engine (pure functions, no I/O) |
| `internal/billing`, `internal/mailer` | Stripe and SMTP |
| `internal/profiles`, `internal/configfile` | `profiles.json` and `config.json` |
| `internal/apiclient`, `internal/mcp` | The Go API client and the MCP server |
| `internal/web` | The built UI, embedded with `go:embed` |
| `ui/` | The web UI: React, Vite, TypeScript. `ui/mock/` is the mock API. |
| `images/` | Dockerfiles of the den images (`desktop`, `shell`), embedded in the binary |
| `desktop/` | The desktop app (Wails v3). See [desktop/README.md](../desktop/README.md). |
| `deploy/` | Server image and compose files. See [Self-hosting](self-hosting.md). |
| `scripts/` | Installers and packaging scripts |
| `docs/` | This documentation |

## Make targets

| Target | What it does |
|---|---|
| `make ui` | Installs the UI packages and builds the UI into `internal/web/dist` |
| `make build` | Builds `bin/knoll` for this machine (also builds the UI when needed) |
| `make test` | `go test ./...` and the UI tests (`bun run test`) |
| `make lint` | `go vet`, `gofmt`, the UI type check and lint, and `actionlint` for the workflows |
| `make images` | Builds the den images `knoll/desktop` and `knoll/shell` in the current Docker engine |
| `make desktop` | Builds `bin/knoll-desktop` and `bin/knoll` |
| `make icons` | Makes the app icons in `desktop/build/` from `desktop/assets/*.svg` |
| `make dist-cli` | CLI archives for every OS and CPU in `dist/` |
| `make dist-desktop` | Desktop packages of this OS in `dist/` |
| `make dist-windows` | The Windows installer and `.zip`, cross-built on any OS (needs `makensis`) |
| `make dist-linux-container` | The Linux `.deb` and AppImage, built in an Ubuntu 22.04 container |
| `make release RELEASE=x.y.z` | Builds and publishes a release. See [Releasing](releasing.md). |
| `make clean` | Removes `bin/`, `dist/` and generated Windows resources |

The version comes from `git describe`. To set it, use `make build VERSION=v0.3.0`.

## Run from source

Use a separate state folder, so that your tests do not change `~/.knoll`:

```sh
make build
KNOLL_HOME=/tmp/knoll-dev bin/knoll serve
KNOLL_HOME=/tmp/knoll-dev bin/knoll ui --open
```

To also run a relay on the same machine:

```sh
KNOLL_HOME=/tmp/knoll-dev bin/knoll serve --relay-host --relay-listen 127.0.0.1:7780
```

## The UI with the mock API

You can work on the UI without a Go server. The Vite dev server includes an in-memory mock of the whole API, with demo nodes, dens, teams and a drawn desktop.

```sh
cd ui
bun install
bun run dev
```

Then open the URL that it prints, with `#token=dev`, for example `http://localhost:5173/#token=dev`.

| Variable | Effect |
|---|---|
| `KNOLL_MOCK_CONTEXT=relay` | Show the relay UI. Sign in as `demo@knoll.dev` with the password `den123` (also `alice`, `bob`, `carol` and `dave` at `knoll.dev`). |
| `KNOLL_MOCK_ONBOARDED=1` | Skip the first-run flow |
| `KNOLL_MOCK_PLANS=off` | Unlimited teams, no Plan tab |
| `KNOLL_MOCK_SIGNUP=open\|invite\|closed` | The signup mode of the mock relay |
| `KNOLL_MOCK_EMAIL=off` | No email sign-in |
| `KNOLL_MOCK_SOUND=none\|many\|port` | A den without a sound server, with too many listeners and microphones, or without a sound port. Without it, the mock dens play a tone each second. |
| `KNOLL_API=http://127.0.0.1:7777` | Use a real Knoll server instead of the mock |

The mock also has pages with fixed tokens: `/device?code=WXYZ-2345`, `/invite?token=wi_demo`, `/login/email?token=we_demo` and `/verify-email?token=wv_demo`.

Other UI commands:

```sh
bun run test        # vitest
bun run typecheck
bun run lint
bun run build       # writes internal/web/dist
```

### Screenshots

`bun run screenshots` writes the screenshots of `docs/images/` again. It starts the mock UI on a free port, opens each page of the scenario `?mock=readme` (`ui/mock/readmeScenario.ts`) in headless Chrome, and saves a PNG at 1280 pixels wide. `den-desktop` also gets a dark copy. Add names to write only those shots, for example `bun run screenshots dens nodes`.

- The script finds Google Chrome, Chromium or Microsoft Edge. Set `CHROME=<path of the browser binary>` for another place.
- When `pngquant` is on the PATH, the script makes the files smaller.
- The desktop in the shots is `ui/mock/assets/desktop.png`, a screenshot of a real desktop den (1280x800). The other scenarios show a drawn desktop.
- Look at each file before you commit it. Keep the total size of `docs/images/` below 2 MB.

## Tests

Run the tests on your machine before you push:

```sh
make test
make lint
```

The GitHub Actions workflows:

- `ci` runs `make lint`, `shellcheck`, the UI tests, `go test ./...` and the Windows desktop tests. It runs on a push to `main`, on a pull request from a branch of this repository, and by hand. A pull request from a fork runs no workflow.
- `release` builds and publishes a release when a maintainer starts it (see [Releasing](releasing.md)).

## Documentation

- Write in ASD-STE100 Simplified Technical English: short sentences, active voice, simple tenses, one name for one thing.
- Use the terms in [Architecture](ARCHITECTURE.md#terms) (den, node, runtime, relay), and obey its naming rule.
- When you change an interface, change [Architecture](ARCHITECTURE.md) first.
- Screenshots in `docs/images/` come from `bun run screenshots` in `ui/` (see [Screenshots](#screenshots)). Do not edit them by hand.
