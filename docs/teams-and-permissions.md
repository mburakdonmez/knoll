# Teams and permissions

A team lives on one relay. It holds members, nodes, groups and permission rules. A user can be in many teams, on many relays. This page shows who can do what in a team, and how to change it.

You manage a team in the relay UI (**Team** page) or with the CLI (`knoll team`, `knoll member`, `knoll invite`, `knoll group`, `knoll rule`).

## Roles

Each member has one role:

| Role | What the member can do |
|---|---|
| **owner** | Everything. Only an owner can manage billing, delete the team, and make or remove other owners. A team always keeps one owner. |
| **manager** | Everything, except billing, team deletion and owner changes. Managers invite people, link nodes and write rules. |
| **member** | The member defaults, plus or minus the rules |
| **viewer** | `view` only, unless a rule allows more. A viewer sees the names of the other members only. |

Rules do not apply to owners and managers.


```sh
knoll member ls
knoll member role ann@example.com manager
knoll member rm bob@example.com          # your own email: you leave the team
```

## Actions

A permission is an action on a node or on a den:

| Action | On a node | On a den |
|---|---|---|
| `view` | See the node and its runtimes | See it, screenshots, logs, the display in view-only mode |
| `use` | | Control the display, terminal, files, commands, start, stop |
| `forward` | | Enable and disable ports, forward them (tunnels) |
| `expose.team` | | Share a port as a relay route with team members or named users ([Routes](routes.md)) |
| `expose.link` | | Share a port as a relay route with a secret link |
| `expose.public` | | Share a port as a relay route with anyone |
| `expose.port` | | Share a port as a public TCP or UDP port of the relay |
| `connect` | | Open a connect entrance with `knoll connect`. Whoever may view the den has it, unless a rule denies `connect`. |
| `create` | Create dens on the node | |
| `delete` | | Delete the den |
| `manage` | Tags, runtimes, rename, remove | Tags |
| `upgrade` | Update the Knoll of the node to a newer version | |

A den action also needs `view` on the node of the den.

`upgrade` is separate from `manage`. A manager can give `upgrade` to a member with a rule, and keep `manage` for themselves. `manage` alone does not give `upgrade`.

`use` also allows `forward`, unless a rule denies `forward`. A rule that allows `forward` gives forwards without `use`. Proxy URLs of HTTP ports still need `use`.

A route needs `forward` and the `expose` action of its access mode. The relay checks the creator of the route on every request: when the creator loses one of these actions, the route stops.

Secrets of the team have their own actions: `list`, `use`, `read`, `write`, `delete` and `manage`. See [Secrets](secrets.md#permissions).

## Member defaults

Without a matching rule, a member gets the team defaults:

- On nodes: `view` and `create`.
- On the dens of other people: `view`.
- On the dens that the member created: `view`, `use`, `forward`, `expose.team`, `expose.link`, `delete` and `manage`. `expose.public` and `expose.port` need a rule, or an owner or manager.
- On secrets: `list` and `use`.

A viewer gets `view` on nodes and dens, and nothing on secrets.

To change the defaults, use the **Settings** tab of the team, or:

```sh
knoll team defaults --node-actions view,create --den-actions view
knoll team defaults --den-actions ""     # members see only their own dens
knoll team defaults --secret-actions list   # members see secret names, but cannot use them
```

## Rules

A rule allows or denies actions to a subject on a resource. For a member or a viewer, Knoll takes every rule that matches the caller and the resource:

1. A matching `deny` rule wins.
2. Else a matching `allow` rule wins.
3. Else the defaults apply.

| Part | Values |
|---|---|
| Subject | `user:<email>`, `group:<name>`, `role:member`, `role:viewer`, `everyone` |
| Resource | `node:<node>`, `den:<node>/<den>`, `node-tag:<tag>`, `den-tag:<tag>`, `nodes:*`, `dens:*`, `secret:<name>`, `secret-tag:<tag>`, `secret:*` |
| Actions | `view`, `use`, `forward`, `expose.team`, `expose.link`, `expose.public`, `expose.port`, `connect` (dens only), `create`, `delete`, `manage`, `upgrade` (nodes only). On secrets: `list`, `use`, `read`, `write`, `delete`, `manage`. |


Examples:

```sh
# The ops group can use production dens.
knoll rule add --subject group:ops --resource den-tag:prod --allow view,use

# Members cannot create dens on build-box.
knoll rule add --subject role:member --resource node:build-box --deny create

# Ann can use one den.
knoll rule add --subject user:ann@example.com --resource den:build-box/dev --allow use

# Everyone can watch every den, for a read-only demo.
knoll rule add --subject everyone --resource dens:* --allow view --note "read-only demo"

# The ci group can forward ports of the CI dens, but not use their display or terminal.
knoll rule add --subject group:ci --resource den-tag:ci --allow view,forward

# The ops group can update Knoll on the GPU nodes, without manage.
knoll rule add --subject group:ops --resource node-tag:gpu --allow upgrade

# The ops group can read the values of the production secrets.
knoll rule add --subject group:ops --resource secret-tag:prod --allow read

knoll rule ls
knoll rule rm r12
```

The rule editor in the UI shows each rule as a sentence before you save it, for example "group ops: deny use on dens tagged prod".

## Groups

A group is a set of members. Use it as the subject `group:<name>` of a rule.

```sh
knoll group create ops --member ann@example.com --member bob@example.com
knoll group add ops carol@example.com
knoll group remove ops bob@example.com
knoll group ls
```

## Tags

Tags are labels on nodes and dens. The relay keeps them for each team, so two teams can tag the same node in different ways. Rules match tags with `node-tag:<tag>` and `den-tag:<tag>`. To change tags, you need `manage` on the node or the den.

```sh
knoll node tag build-box --add prod,gpu
knoll den tag dev prod
```

In the UI, select the pencil button in the **Tags** column of the **Nodes** page, or **Edit tags** on a node page or a den page.

## View-only display

A user with `view` but not `use` on a desktop den can watch its display and hear its [sound](audio.md) but cannot control it or use a microphone in it. The relay enforces this: it drops the keyboard, mouse and clipboard messages of that user after the VNC handshake.

Any user can also select **View only** on the display toolbar, to watch without a risk of a stray click.

## Invites

Owners and managers invite people by email:

```sh
knoll invite create --email bob@example.com --role member
knoll invite ls
knoll invite rm <invite id>
```

When the relay has SMTP, it sends the invite link by email. Else the CLI and the **Invites** tab show the link, and you send it yourself. Only an owner can invite a new owner. Pending invites count as members for the plan limits.

A person opens the link to join. With the relay signup mode `open` or `invite`, the link can also create a new account. With `closed`, invites work only for existing users. A signed-in user can also run `knoll invite accept <invite link or token>`.

## Nodes in a team

A node joins a team through a link. To link a node, you must be an owner or a manager, or have a pairing code. See [Relay](relay.md#how-a-node-joins-a-team).

```sh
knoll node ls
knoll node rename build-box builder
knoll node rm builder            # the node leaves the team, its dens stay on the machine
```

`knoll node rm` removes the node from the team, also when the node is offline. The link of the node stops working, but the dens of the link stay on the machine. To delete them, the owner of the machine runs `knoll link rm <link id>` there. `knoll link ls` on that machine shows the link id.

The own node of a relay host has no link. Its dens stay too, and `knoll den rm` on that machine deletes them. The node joins the team of the relay operator again when `knoll serve` starts there, or when someone saves the settings of that machine.

## Errors

| Code | Cause |
|---|---|
| `forbidden` | Your role or a rule does not allow the action |
| `quota_exceeded` | Only on a relay with plans on. The plan of the team has no room for one more member, node or den. See [Plans and billing](plans-and-billing.md). |
