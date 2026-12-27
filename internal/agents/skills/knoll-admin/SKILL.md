---
name: knoll-admin
description: Administer Knoll from the CLI as a team owner or manager, or as a relay operator. Teams, members and roles, groups, permission rules, invites, API tokens, node links and pairing, node tags and recording folders, and Knoll upgrades of nodes and relays. Use it when the user asks to give someone access, limit an agent, add a node, or upgrade Knoll. These tasks have no MCP tools.
---

# Knoll administration

Only the CLI does these tasks. Add `--json` when you parse the output. Use `--team TEAM` to act on a team that is not the default team of the profile.

Ask the user before each change. Most commands that delete ask first on a terminal, and without a terminal they need `--yes`. Give `--yes` only after the user agrees. Some commands do not stop for you: `knoll den rm` deletes at once without a terminal, also without `--yes`. `knoll rule rm`, `knoll group rm`, `knoll invite rm`, `knoll token rm` and `knoll session rm` never ask.

## Who may do what

| Role | Can do |
|---|---|
| `owner` | Everything in the team, also delete it and buy seats |
| `manager` | Members, invites, groups, rules, nodes and secrets |
| `member` | What the team defaults and the rules allow |
| `viewer` | See only |

The relay operator manages the whole relay with `knoll admin`. Anyone else gets `forbidden` there.

## Teams and members

```sh
knoll team ls --json
knoll team show --json
knoll team create "Build team" --use
knoll member ls --json
knoll member role ann@example.com manager
knoll invite create --email bob@example.com --role member
knoll invite ls --json
```

## Groups and rules

Owners and managers are not affected by rules. A matching deny wins over an allow.

```sh
knoll group create ops --member ann@example.com
knoll group add ops bob@example.com
knoll rule ls --json
knoll rule add --subject group:ops --resource den-tag:prod --allow view,use
knoll rule add --subject role:member --resource node:build-box --deny create
knoll rule rm 3f9a0c1d2b4e5f60
knoll team defaults --node-actions view,create --den-actions view
```

- Subjects: `user:<email>`, `group:<name>`, `role:<member|viewer>`, `everyone`.
- Resources: `node:<node>`, `den:<node>/<den>`, `node-tag:<tag>`, `den-tag:<tag>`, `nodes:*`, `dens:*`, `secret:<name>`, `secret:*`, `secret-tag:<tag>`.
- Node and den actions: `view`, `use`, `create`, `delete`, `manage`. Secret actions: `list`, `use`, `read`, `write`, `delete`, `manage`.

## Access for an agent or CI

Give the smallest access that works:

1. Make an API token that works in one team:

   ```sh
   knoll token create ci-agent --expires-days 90
   ```

2. Give the token to the agent, not to the chat. The agent signs in with `knoll login --relay https://relay.example.com --api-token wt_...`, or sets `KNOLL_TOKEN`.
3. Limit the account with rules on node tags or den tags.

## Nodes

```sh
knoll node ls --json
knoll node tag build-box --add gpu
knoll node rename build-box builder
knoll node folders ls build-box --json
knoll node folders add build-box /data/recordings
knoll pair
knoll link ls --json
knoll link add
```

- `knoll pair` prints a pairing code. On the new node, the user runs `knoll link add --relay URL --code CODE`.
- `knoll link add` (with `--profile` and `--team`) links this machine to a team.
- `knoll link set-url LINK URL` changes the relay URL of one link after the relay moved. The dens stay. Do it for each link of the relay. Never use `knoll link rm` for this.
- Move all links before you remove a profile with the old URL. `knoll profile rm` and `knoll logout` delete the links that still belong to the profile, with their dens. A moved link does not belong to it any more.
- `knoll profile rm` and `knoll logout` need `--yes` without a terminal when they can delete dens. The error names the links and the number of dens. Show it to the user, and add `--yes` only after the user agrees.
- `knoll link rm LINK` leaves the team and deletes all dens of the link. Ask first.
- `knoll link ls` (without `--json`) also shows lost links: dens of this machine have them, but `config.json` does not. Knoll keeps these dens. Show the user the ways out: restore the `config.json` that has the link, `knoll link move-dens LOST --to LINK` or `--local`, or `knoll link rm LOST`, which deletes the dens. Never pick one without the user. After `--to`, the members of that team can use the dens with all files and environment variables in them, also the ones with secret values. `--to` needs all dens of the lost link to be stopped: ask before you stop them. It also refuses a den whose container the runtime does not know. If this machine already has a new link to the same team, use `--to` with that link, not the restore.
- `knoll node rm NODE` removes a node from the team. Its link stops working, but its dens stay on the machine. Ask first. To delete the dens is a separate decision of the owner of the machine: `knoll link rm LINK` there deletes all dens of the link. The own node of a relay host has no link, so its dens stay until the user deletes them there with `knoll den rm`. Without a terminal, this command deletes at once, also without `--yes`. Run it only when the user asks for it and names the dens.

## Upgrades

```sh
knoll relay ls --json
knoll node upgrade build-box
knoll relay upgrade
knoll upgrade --all
knoll update --check
```

- A node that shows "needs upgrade" or a `needs_upgrade` error runs an older Knoll. Run `knoll node upgrade <node>`.
- A node installed with Homebrew, the `.deb` package or a container cannot update itself. The command prints what to run on that machine. Tell the user.
- `knoll relay upgrade` needs the relay operator. A node that also runs the relay upgrades as the relay: `knoll node upgrade` of it needs the relay operator too.
- `knoll upgrade --all` upgrades every node and relay host that the user may upgrade, then this machine (it restarts last). It needs a running `knoll serve` or the app. Each relay restart drops its nodes for a few seconds: ask first.
- `knoll update` updates the `knoll` on this machine.

## Relay operator

```sh
knoll admin usage --json
knoll admin users ls --json
knoll admin teams ls --json
knoll admin teams create "Build" --owner ann@example.com --json
knoll admin signup get
knoll admin secrets status --json
knoll admin entrances --json
knoll admin teams limits build --json
```

- `knoll admin entrances set` changes the entrance modes, the routes URL, the relay port range and the default team limits. The modes `public` and `port` let anyone on the internet reach den ports: ask the user first.
- `knoll admin teams limits <team>` sets the own limits of a team (`--bandwidth`, `--connections`, `--requests-per-min`), or `--default` removes them.
- MCP: `get_entrance_settings`, `update_entrance_settings`, `set_team_entrance_limits`.

## When something fails

| Error | Do this |
|---|---|
| `forbidden` | The account needs a higher role, or this is an operator task. Ask the user. |
| `quota_exceeded` | Plans are on and the team is at its limit. The owner runs `knoll billing show`. |
| `unauthorized` | Ask the user to run `knoll login --relay URL` again. |
| `conflict` with a command | Run that command on the node machine, or ask the user to. |
