---
name: knoll
description: Use Knoll to run isolated Linux environments (dens) for a task, through the knoll CLI or the Knoll MCP tools. Read this first when the user mentions Knoll, a den, a Knoll node, relay or team, or asks for a sandbox, a clean Linux machine or a desktop to test in. It explains the model, how to pick a node, --json output, permissions, and which other knoll-* skill to load.
---

# Knoll

Knoll runs **dens**: isolated Linux containers (Ubuntu 24.04). Inside a den you are user `knoll`, with passwordless `sudo`, and the home folder is `/home/knoll`.

| Term | Meaning |
|---|---|
| den | One environment. Kind `desktop` (XFCE desktop, screenshot and input tools) or `shell` (no display). |
| node | A machine that runs dens. `ready: true` means that it has a runtime and the den images. |
| relay | A server that connects people and nodes. A user signs in to a relay. |
| profile | One signed-in relay account on this machine. |
| team | A group on a relay. Nodes, dens and secrets belong to a team. |

## Two ways to use Knoll

- **MCP tools** (`list_nodes`, `create_den`, `exec`, `screenshot`, ...). Use them when they are available. They return structured results, images and the next step on an error.
- **CLI** (the `knoll` command). Use it when you have a shell and no MCP tools, for scripts, and for team and relay administration. The MCP server has no admin tools.

Add `--json` to every CLI command that you parse. Errors go to stderr as `knoll: <message> (<code>)`, and the exit code is not 0.

## Start here

1. Find the nodes:

   ```sh
   knoll node ls --json
   ```

   MCP: `list_nodes`.
2. Pick a node with `online: true` and `ready: true`. Use its `ref` with `--node` (MCP: `node`). Give `--node` when more than one node is listed.
3. If no node is ready, prepare one (it can take several minutes):

   ```sh
   knoll node prepare --json --yes
   ```

   MCP: `prepare_node`.
4. Find or create a den:

   ```sh
   knoll den ls --json
   knoll den create --kind shell --name task-1 --json
   ```

   MCP: `list_dens`, `create_den`.

   Without `--node` or `--team` (MCP: `node`), the den can be local: in no team, and team secrets cannot attach to it. When this machine is in a team, the CLI warns on stderr and the MCP result says so. People in the team can see a team den, so ask the user before you make one.
5. Do the work. Load the skill for the task (below).
6. Remove dens that you created and no longer need: `knoll den rm task-1 --yes`. MCP: `delete_den`.

## Where commands go

A command goes to the first target that applies:

1. `--url` and `--token` (or the `KNOLL_TOKEN` env variable).
2. A running local Knoll (the desktop app or `knoll serve`). It sees the local node and the nodes of all profiles.
3. The relay of the current profile.

Select an account with `--profile NAME` and a team with `--team TEAM`. If several teams have the slug or name, the command stops and lists the team ids. Use the id, with `--profile` when you have profiles on several relays. With `--url` to a running local Knoll, a profile has no effect: use a node ref in `--node`, and no `--team`. To see the profiles and teams:

```sh
knoll profile ls --json
knoll team ls --json
```

## Permissions

A team member has a role: `owner`, `manager`, `member` or `viewer`. Rules allow or deny actions on nodes, dens and secrets. You act with the permissions of the signed-in account. Do not try to go around a refusal.

## Errors and the next step

| Error | Do this |
|---|---|
| `unauthorized` | Ask the user to sign in again: `knoll login --relay URL`. Do not ask for a password. |
| `forbidden` | Ask a manager of the team for access, or use another den or node. |
| `conflict` with `image_missing` | Run `knoll node prepare --json --yes` (MCP: `prepare_node`), then create again. |
| `unavailable` with "runtime" | Run `knoll runtime ls --json` (MCP: `list_runtimes`), then `knoll node prepare --json --yes`. |
| `quota_exceeded` | Remove dens that you do not need, or ask the team owner for more seats. |
| `needs_upgrade` | The node runs an older Knoll. Tell the user the command in the message, for example `knoll node upgrade <node>`. |

## Other Knoll skills

| Skill | Use it for |
|---|---|
| `knoll-dens` | Create, clone, start, stop and remove dens. Run commands, copy files, read logs, resource usage (`knoll stats`), the activity log, forward ports, tags, secrets. |
| `knoll-desktop` | Desktop dens: screenshots, mouse and keyboard, screen recordings. |
| `knoll-secrets` | Give a den a password or a token without seeing the value. |
| `knoll-admin` | Teams, members, groups, rules, invites, nodes, relays and upgrades (owners, managers, operators). |
