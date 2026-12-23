# Authentication

Knoll has two kinds of sign-in:

- **Local.** The local UI and API of `knoll serve` need the local token in `~/.knoll/local-token`. Only your user account on the machine can read it.
- **Relay.** A relay has its own accounts. You sign in to a relay with one of the login forms below. Each sign-in is saved as a profile.

## Login forms

| Form | Web UI | CLI | Use it for |
|---|---|---|---|
| Password | **Sign in** or **Sign up** tab | `knoll login --relay URL --password --email you@example.com` | People |
| Browser confirmation | **Add profile**, method **Browser** | `knoll login --relay URL` (the default on a terminal) | The CLI and the desktop app, without a password on that machine |
| One-time login token | **Account**, **Sign in another device** | `knoll login --relay URL --token wl_...` | A second machine |
| API token | **Account**, **API tokens** | `knoll login --relay URL --api-token wt_...` | CI, scripts, agents, MCP over HTTP |
| Email link | **Email link** tab | | People, when the relay has SMTP |
| Invite link | The link in the invite | `knoll login --relay URL --signup --email ... --invite <token>` | New team members |

Knoll has no built-in relay address. Give `--relay` the first time. Later commands use the relay of the selected profile.

### Password

```sh
knoll login --relay https://relay.example.com --password --email you@example.com
knoll login --relay https://relay.example.com --signup --email you@example.com   # new account
```

The password comes from `KNOLL_PASSWORD`, else from a hidden prompt, else from one line of standard input. The relay keeps only a bcrypt hash of the password. Login and signup have a rate limit for each client IP address.

To change your password, use the **Account** page. Your other sessions stay signed in. End them on the same page if necessary.

### Browser confirmation (device code)

```sh
knoll login --relay https://relay.example.com
knoll login --relay https://relay.example.com --open    # also open the link in your browser
```

1. The CLI shows a link and a code.
2. Open the link in a browser where you are signed in to the relay.
3. Make sure that the page shows the same code.
4. Approve.

The CLI then gets a session. A code is valid for 10 minutes. The desktop app uses the same flow for **Add profile**.

### One-time login token

On a machine where you are signed in:

```sh
knoll login-token create
```

It prints a token (`wl_...`) and the `knoll login --token ...` command for the other machine. The token works one time, for 10 minutes.

### API tokens

An API token (`wt_...`) is a long-lived bearer token. Use it where nobody can approve a browser sign-in.

```sh
knoll token create ci                     # works in the selected team only
knoll token create ci --expires-days 90
knoll token create agent --any-team       # works in all your teams
knoll token ls
knoll token rm <token id>
```

The relay shows a token one time. Then use it:

- As a profile: `knoll login --relay URL --api-token wt_...`.
- On one command: `--url URL --token wt_...`, or `KNOLL_TOKEN=wt_...`.
- As an HTTP header: `Authorization: Bearer wt_...`.

### Email link

When the relay has SMTP, the sign-in page has an **Email link** tab. The relay sends a link that signs you in. The relay always gives the same answer, so nobody can use this form to learn which emails have accounts.

With SMTP, new users must confirm their email by default (`KNOLL_REQUIRE_EMAIL_VERIFICATION=false` turns it off). The first email-link sign-in of an account with an unconfirmed email removes its password, sessions and API tokens: then only the owner of the email has access. See [Self-hosting](self-hosting.md#teams-plans-and-billing).

## Sessions

A sign-in gives a session token (`ws_...`). A session is valid for 30 days, and each use renews it.

```sh
knoll session ls          # * marks this session
knoll session rm <id>     # sign out another device
knoll logout              # end the session of the selected profile and remove the profile
knoll logout --all
```

CAUTION: When `knoll serve` runs, `knoll logout` and `knoll profile rm` also delete the node links that the profile created, with all dens of these links. They show the number of dens and ask first. See [Profiles](cli.md#profiles) in the CLI reference.

The **Account** page lists the same sessions. The CLI never prints a session token.

## Profiles

A profile is one sign-in: a relay URL, an account, its session and a default team. The profiles are in `~/.knoll/profiles.json` (mode 0600). The CLI, `knoll mcp`, the local hub and the desktop app share this file.

The default profile name is `<email>@<relay host>`. Use `--name` on `knoll login` to choose another name.

```sh
knoll profile ls                  # * marks the current profile
knoll profile use work
knoll profile show
knoll profile rename work job
knoll --profile job team ls       # one command with another profile
KNOLL_PROFILE=job knoll node ls
```

You can have many profiles: one for each relay, or many accounts on one relay. A sign-in on one relay gives no access to another relay.

In the local UI, the **Profiles** page lists the profiles, and the profile menu at the top right switches the current profile. In the desktop app, the tray menu also switches it.

## Relay URLs and HTTPS

A relay URL must use `https`, except on a loopback address. To allow `http` on another address, add `--insecure-relay` or set `KNOLL_INSECURE_RELAY=1`. Use this only on a network that you trust.

## Where tokens are stored

| Token | Prefix | Where |
|---|---|---|
| Local token | none | `~/.knoll/local-token` (mode 0600) |
| Session | `ws_` | Your profile in `~/.knoll/profiles.json` (mode 0600). The relay keeps only a SHA-256 hash. |
| API token | `wt_` | Where you put it. The relay keeps only a SHA-256 hash. |
| One-time login token | `wl_` | Nowhere. It works one time. |
| Node token | `wn_` | `~/.knoll/config.json` (mode 0600), one for each link. The relay keeps only a SHA-256 hash. |
