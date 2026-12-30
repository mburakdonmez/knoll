# Activity

Each den has an activity log. It shows who did what in the den, when, and through which path. The node keeps the log. It writes the log for every den, in two modes:

- **Basic** (always on): actions. Start and stop, commands, file changes, ports and forwards, display connections, recordings, secrets.
- **Detailed** (off by default): actions and input. Terminal input lines, display keys and mouse events, clipboard events, typing through the input API.

The **Logs** tab is something else: it shows the output of the main process of the den.

## Where to see it

- **Den page → Activity**: the list, the filters, the follow mode, the session view, the mode switch, the size bar, export, verify and delete.
- **New den → Advanced → Activity log**: Basic or Detailed for the new den.
- CLI: `knoll den activity` (see [CLI](cli.md#activity-log)).
- MCP: `get_den_activity` (see [Agents and MCP](agents-mcp.md)).

## What the basic log keeps

| Group | Actions |
|---|---|
| Lifecycle | create (image, runtime, isolation, resources), start, stop, delete, state changes that no call made (for example a runtime restart), the end of a creation, tag changes, node upgrades |
| Commands | each exec and **Run command**: the command line, the exit code and the duration (not the output), terminal sessions opened and closed with the duration and the bytes |
| Files | make folder, move, copy, delete, change mode, upload, save in the editor, download, archive download and upload: paths and sizes. Lists and reads of folders are not logged. File contents are never logged. |
| Ports | port enable, disable, change and remove, forwards start, stop (with bytes and connections) and errors, port links |
| Display | display connections opened and closed, screenshots saved on the node or on your machine, recordings started, stopped and deleted |
| Secrets | secrets attached, put into the den at a start, and used (names only, never values). A use of a TOTP secret also shows `value`: `otp` (a code) or `secret`, never the code. |
| Log | mode changes, setting changes, log deletes, removals by retention, pauses of detailed logging |

The live preview of the display asks for screenshots all the time. Those screenshots are not logged.

## What the detailed log adds

| Entry | Content |
|---|---|
| `terminal.input` | One entry for each line you type, with the time of the first key and the duration. Control keys show as `^C`, arrows as `⟨up⟩`. |
| `display.input` | One entry for each second of input: each key, each mouse press, release and wheel step with the position, and mouse moves (one for each 100 ms). |
| `display.clipboard` | Text sent to the clipboard of the den: the length and the SHA-256. The text itself only when **Include clipboard text** is on. |
| `input.api` | Each call of the input API: the action, the position, the keys, and the full text of typing. A pointer motion is one entry with the motion mode, the time, the number of steps and the final position, not one entry for each step. |
| `exec.run` | Also the size of the standard input. |

**WARNING:** the detailed log stores what people type. That includes passwords that someone types in the den. Only users with `manage` on the den can read detailed entries. Turn detailed mode on only for dens that need an audit trail.

Clipboard text from the den to the viewer is not logged. File contents are not logged in either mode.

## Actors

Each entry names the actor and the path:

| Actor | Example label |
|---|---|
| A relay user in the web UI | `ana@example.com` |
| The CLI or MCP through a relay | `CLI via ana@example.com`, `MCP via ana@example.com` |
| An AI agent through MCP | `agent:claude-code via ana@example.com` (the MCP client name) |
| An API token | `token deploy (ana@example.com)` |
| The person at the node machine | `Local user`, `CLI (local)`, `agent:codex (local)` |
| A hub on its own, for example a forward error that the hub finds when it starts | `hub (local)`, `hub via ana@example.com` |
| The node itself | `node` |

The path (`via`) is `relay` (with the relay host, the source IP and the request id), `local` (the hub of the node) or `node`. The relay sets the user, the email, the token name and the IP. A client cannot fake them. The client and agent names come from the client, and the relay does not check them.

## Size and retention

| Mode | Kept | Size cap | At the cap |
|---|---|---|---|
| Basic | 30 days | 50 MB | The oldest entries go first. |
| Detailed | 7 days | 1 GB | Detailed logging pauses. It starts again when retention frees space, or when you increase the cap. |

Change the values for each den (**Settings** on the Activity tab, or `knoll den activity mode --retention --max-size`), or the node defaults (`PUT /api/v1/activity/defaults`). A deleted den keeps its log for 7 days. If the den comes back in that time (see [Dens in another engine](runtimes.md#dens-in-another-engine)), the log stays, with its entries and its settings.

When the basic log is larger than a new size cap, the node removes the oldest basic entries until the log has 90 % of the new cap.

Retention removes entries from the oldest one on, and stops at the first entry that is not old. When the clock of the node was wrong, an entry with an old time can stay until the entries before it are old too.

The node compresses each entry with zstd and a dictionary that is part of Knoll. Entries of a node before compression stay readable.

Measured disk use, a 12-minute session of each kind through a relay on a test node (November 2026). "Before" is the same session without compression:

| Use | MB per hour of entries, before → now | MB per hour of database file, before → now |
|---|---|---|
| Active desktop use over VNC, detailed: the mouse moves half of the time, 3 keys a second a quarter of the time, a click every 5 s, a wheel step every 2 s, a clipboard paste every minute, an input API call every 15 s | 2.9 → 1.6 | 3.2 → 1.7 |
| Active terminal use, detailed: 3 keys a second, a line every 4 s | 0.65 → 0.39 | 0.70 → 0.43 |
| Basic only: a command every 10 s, a file upload every minute | 0.32 → 0.18 | 0.31 → 0.16 |

The file column writes the entries of each session into a file of its own. The real file of the three sessions together grew by 4.6 MB per hour before and 2.3 MB per hour now. An entry through a relay is larger than a local one: it also stores the user, the relay, the IP and the request id. `TestMeasureDetailedDiskUse` plays local sessions on a test clock and stays below these values.

The UI and the CLI show the rounded-up estimate: 2 MB per hour of desktop use and 0.5 MB per hour of terminal use. A basic entry uses about 0.4 KB.

Compression costs about 15 µs for each entry (34 µs at p99). The node compresses in its writer, so the input of a den never waits for it. A page of 670 compressed entries reads in 31 ms through the hub, and the same page of plain entries in 28 ms.

**Disk guard:** when the disk of the node has less than 5 % free, the node pauses detailed logging for all dens. The Activity tab shows why. Basic logging continues.

## Tamper evidence

The node keeps three hash chains for each den: basic, detailed, and the log's own entries. The hash of each entry is SHA-256 of the hash before it and the entry. Retention and **Delete log** remove only the oldest entries of a chain. The chain stores the hash of the last removed entry (the anchor), and a log entry records each new anchor. One removal has one log entry, with the number of removed entries.

**Verify** (`GET .../activity/verify`, `knoll den activity verify`) finds:

- an entry that someone changed,
- an entry that someone removed from the middle or the end of a chain,
- a removal that the log does not record.

Someone with write access to the node database can write a new chain from the start. To find that, keep exports, or note the head hash from the status. The head of a later export must contain the earlier entries.

**Delete log** needs the den name as a confirm. It removes the basic and detailed entries. The log entries stay, and a new `activity.delete` entry records the delete. Delete log cannot remove that entry. When a den moved from a [lost link](cli.md#dens-without-a-link) to another team, that team cannot delete the log or change its settings. Only the local Knoll of the machine can.

## Permissions

| Action | Needs on the den |
|---|---|
| Read basic entries, status, verify, export of basic entries | `view` |
| Read or export detailed entries | `manage` |
| Change the mode or the settings, delete the log | `manage` |
| Report a forward, a port link or a local screenshot (hubs and relays do this) | `use` |
| Read or change the node defaults | `view` / `manage` on the node |

Through a relay, the relay checks each call as for every other node call. A caller without the right gets 403. On the local hub, the person at the machine has every right.

The relay does not keep its own copy of the log. It sends the identity of the caller with each call, and it reports tag changes and port links to the node. So one log with one chain holds everything.

## Export

**Export** writes JSON Lines (one entry per line) or CSV, oldest first. Each entry has its hash. The desktop app asks where to save the file.

The file has the entries that are in the log when the export starts. Retention, the size cap or **Delete log** can remove some of them before the node reads them. Then the export stops with an error. Start it again.
