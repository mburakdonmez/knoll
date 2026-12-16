# Security policy

## Report a vulnerability

Do not report a security problem in a public issue, pull request or discussion.

Send an email to <donmezmehmetburak@gmail.com> with the subject "Knoll security". Or use **Report a vulnerability** on the **Security** tab of the GitHub repository, when it is available.

Give this information:

- The Knoll version (`knoll --version`) and the OS.
- The part that has the problem: runner, runtime, relay, local hub, desktop app, CLI or MCP server.
- The steps to make the problem happen again, and what an attacker can do with it.

## What happens next

1. We answer as soon as possible.
2. We examine the report and tell you if we accept it.
3. We make a fix and agree on a date to publish it with you.
4. We credit you in the release notes, if you want.

## Supported versions

Only the latest release gets security fixes.

## Scope

Examples of problems in scope:

- A process in a den gets access to the host, to the runtime, or to another den.
- A user gets access to a team, node or den that their role and the rules do not allow.
- A token leaks, or a login form lets a person sign in without the right credentials.
- A view-only user controls a display.

The threat model and its known limits are in [docs/security.md](docs/security.md). A known limit is not a vulnerability. The open known limits:

- A relay can see the traffic that it relays.
- A team member who may create dens on your node can choose `runc` and any image, and a den can reach the local network of the node and the cloud metadata address `169.254.169.254`. Add only people that you trust to the teams that use your nodes. A fix is planned. See [Known limits](docs/security.md#known-limits).
