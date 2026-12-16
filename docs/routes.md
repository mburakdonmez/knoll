# Routes

A route shares an HTTP app of a den at its own address on the relay, for example:

```
https://shop--acme.apps.example.com/f/acme/shop/
https://relay.tail1234.ts.net:28101/f/acme/shop/
```

The relay serves the route. The laptop that made it can be off. The den node needs no open port.

## Before you start

The relay operator must give the relay a routes URL. See [Self-hosting](self-hosting.md#routes-host). Without a routes URL, the relay makes no routes and says so.

## Addresses

A browser keeps cookies, storage and service workers for each origin (scheme, host and port). When two apps share an origin, the page of one app can read the other app with the cookies of the visitor. So each route gets its own origin. The form of the routes URL sets how:

| Routes URL | Address of a route | Use it for |
|---|---|---|
| `https://*.apps.example.com` | `https://<name>--<team>.apps.example.com/f/<team>/<name>/` | A public relay with a wildcard DNS record. When `<name>--<team>` does not fit one DNS label (63 characters), the host is `re-<id>.apps.example.com`. |
| `https://relay.tail1234.ts.net:28100-28149` | `https://relay.tail1234.ts.net:<port>/f/<team>/<name>/` | A relay without a wildcard name, for example in a tailnet. Each route gets one port of the range. |
| `https://apps.example.com` | `https://apps.example.com/f/<team>/<name>/` | One shared origin. Routes run only while the relay has one team. |

On its own origin, a route keeps all cookies of its app. The relay sets its session cookie without `Domain`, so only the address of the route gets it.

All route addresses are one site for the browser. So the relay refuses a request from the page of another route: a fetch, a form POST or a WebSocket. A link to another route works. An app that calls another route from its page gets 403: call the other app from the server of the app instead. A route with a sign-in also refuses such requests from other sites. See [Security](security.md).

On a wildcard host, a new route with the name of a deleted route gets the same address. Its first page clears the storage and the service workers of the old app (`Clear-Site-Data`).

With a port for each route:

- Browsers send the cookies of a host to all its ports. So the relay keeps every cookie of the app under the path `/f/<team>/<name>`, also with **Rewrite cookie paths** off. The relay never sends a cookie of another route to the app.
- A cookie that the JavaScript of an app sets with `path=/` goes to the other routes of the host. Use a wildcard host when apps do that.
- Apps cannot install a service worker. A deleted route gives its port to the next route. The first page of a new route on a used port clears the storage of the port (`Clear-Site-Data`).

On one shared origin, the apps of all routes share the cookies and the storage of the visitor. The relay refuses service workers there. When a second team comes, the routes stop and show why, until the operator sets a wildcard host or a port range.

The address of the relay UI is never a route address. An app on the UI address could read the sign-in of every visitor.

An old link of the shared form (`/f/<team>/<name>/` on the relay address or on the bare routes domain) goes to the address of the route.

## Make a route

```sh
knoll den expose dev 3000 --route shop
```

1. The port is enabled when necessary.
2. The command shows the route address.
3. The route stops when you press Ctrl-C. To keep it, add `--persist`. Remove a kept route with `knoll den forwards rm <ref>`.

An agent uses the MCP tool `create_entrance` with `kind: route`.

In the UI, **Relay** next to **Proxy URL** of a port makes a route with a secret link in one click. See [The Relay link](ports.md#the-relay-link).

## Who may open it

| `--who` | Who gets in | Permission of the creator |
|---|---|---|
| `team` (default) | Team members, after they sign in to the relay | `expose.team` |
| `users` | The team members of `--user` and the groups of `--group` | `expose.team` |
| `link` | Anyone with the secret link. Knoll shows the link one time. | `expose.link` |
| `public` | Anyone. Type the den name with `--yes-public`. | `expose.public` |

Every route also needs `forward` on the den. The creator of a den has `expose.team` and `expose.link`. `expose.public` needs a rule, or an owner or manager. See [Teams and permissions](teams-and-permissions.md).

The relay checks the creator on every request. When the creator leaves the team or loses a permission, the route stops and shows the reason.

The relay operator chooses which modes are on (`team`, `link` and `connect` by default; `public` is off).

More limits:

- `--allow-ip` (repeat it) accepts only these addresses or CIDR ranges.
- `--expires 2026-12-31T18:00:00Z` stops the route at that time.
- `--idle-expiry 24h` (API `access.idle_expiry_sec`, MCP `idle_expiry_sec`) stops the route after that time without a request, 1m to 720h. Each request moves `expires_at` forward. The **Relay** link of the UI uses a day.

## Sign-in

A visitor of a `team` or `users` route without a session goes to the relay UI. The UI shows the app and asks **Continue to shop as ann@example.com**. The relay then sets a cookie for this route only, on the address of the route. The cookie lasts 24 hours without use and 30 days at most. A relay restart signs everyone out of routes.

A visitor of a `link` route opens the link one time. The relay sets the cookie and removes the secret from the address. To stop the old link, make a new one in the API (`access.new_link`).

The app never gets the route cookie or the secret.

## Options

| Flag | Default | What it does |
|---|---|---|
| `--keep-path` | off | **Keep the path**: keep `/f/<team>/<name>` in the path of the app (API `route.strip_prefix: false`). It also turns off the absolute-path fallback. The older flag `--strip-prefix=false` still works, with a note. |
| `--no-path-fallback` | on | **Find absolute paths** off (API `route.path_fallback: false`): see [Absolute paths](#absolute-paths) |
| `--add-prefix /app` | none | Put a path in front of the path of the app |
| `--rewrite 'regex=>replacement'` | none | Change the path with an RE2 rule. Repeat it, max 16. Rules apply in order, after the prefixes. |
| `--host-header H` | the host of the route address | The `Host` header of the app |
| `--origin https` | `http` | The app speaks HTTPS |
| `--origin-sni N` | `localhost` | The TLS server name of an HTTPS app |
| `--tls-verify` | off | Check the certificate of an HTTPS app |
| `--req-header 'set:K=V'` | none | Change a request header: `set`, `add` or `remove:K` |
| `--resp-header 'remove:K'` | none | Change a response header. A `Set-Cookie` goes through the cookie rules of the app: no `Domain`, no relay cookie |
| `--no-redirect-rewrite` | rewrite | Keep the `Location` headers of the app |
| `--no-cookie-rewrite` | rewrite | Keep the cookie paths and domains of the app |
| `--connect-timeout 30s` | 30 s | Time to connect to the app |
| `--idle-timeout 1h` | 1 h | An idle connection to the app closes |
| `--no-websocket` | allowed | Refuse WebSocket connections |

The app gets `X-Forwarded-For`, `X-Forwarded-Proto`, `X-Forwarded-Host` and, with the prefix stripped, `X-Forwarded-Prefix`. `X-Forwarded-For` and `--allow-ip` use the client address: behind a proxy in `--trusted-proxy` (for example `tailscale serve`), the address that the proxy got.

With the prefix stripped, the relay rewrites:

- A `Location` of `/login` to `/f/<team>/<name>/login`. An absolute address of the app itself becomes the route address.
- A cookie with `Path=/` (or a path under `--add-prefix`) to the route path. It removes `Domain`.

## Absolute paths

An app page often uses absolute paths: `<script src="/assets/app.js">`, `fetch('/api/x')`, `<form action="/login">`, or a WebSocket to `/ws`. These paths are outside `/f/<team>/<name>/`. With the prefix stripped and `path_fallback` on (the defaults), the relay finds the route of such a request.

On the own address of a route (a host or a port for each route), the address names the route:

1. The relay answers `307` to the same path under the route, for example `/f/<team>/<name>/assets/app.js`. The browser sends the request again there, with its method, its body and the cookies of the app. The route then checks the access as usual.
2. A WebSocket cannot follow a redirect. The relay sends it to the app at its path (`/ws`) when its `Origin` is the address of the route and the browser has a session of the route.

On one shared origin, the relay needs more:

1. A same-origin `Referer` under `/f/<team>/<name>/` names the route.
2. Without a `Referer`, the fallback cookie names the route. The relay sets the cookie `knoll_fallback` (`Path=/`, `HttpOnly`, `SameSite=Lax`) when a browser tab opens a page of the route. It names the last route that the browser opened. The app never gets it.
3. The relay answers `307` as above. A WebSocket goes to the app when its `Origin` is the shared origin and the fallback cookie holds a valid session of that route.

The relay refuses the fallback (404) for:

- a `Referer` of another origin, and a request with `Sec-Fetch-Site: cross-site` or `same-site`,
- on the shared origin, a request with no `Referer` and no fallback cookie,
- a route with **Keep the path** on, or with `path_fallback` off.

A WebSocket whose `Referer` names a route other than the route of the fallback cookie gets 403.

