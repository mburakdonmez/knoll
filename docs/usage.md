# Usage

Knoll shows the resource use of each den and of each node, live and as history. The node reads all values from outside the den. No agent runs in the den.

## Where to see it

- **Den page → Usage**: tiles for CPU, memory, disk, network, block IO and PIDs, charts with a range (1 h, 24 h, 7 d, 30 d, 1 y), and the top processes (**Show processes**).
- **Dens page**: a CPU and memory column, one line per row. It shows from 1200 px wide. From 900 to 1199 px it hides. Below 900 px each den is a card that shows the usage.
- **Node page → Usage**: the host totals, the share of the dens, the engine and Knoll, the top dens, and the history.
- **Nodes page**: a header with the CPU and memory used on all online nodes, and the top dens of all nodes.
- CLI: `knoll stats`, `knoll den stats`, `knoll node stats` (see [CLI](cli.md#usage)).
- MCP: `get_den_usage`, `get_node_usage` (see [Agents and MCP](agents-mcp.md)).

## Metrics

| Metric | Source | runc | gVisor (runsc) | Engine in a VM (macOS, Windows) |
|---|---|---|---|---|
| CPU (cores, % of the limit) | cgroup `cpu.stat`, else the engine stats API | yes | yes (includes the sandbox kernel) | yes, a share of the VM |
| Memory (working set, limit) | `memory.current` − `inactive_file` | yes | yes, includes the sandbox kernel and `/tmp` | yes |
| Network rx / tx | `/proc/<pid>/net/dev` of the container | yes | yes | yes |
| Block IO read / write | cgroup `io.stat` | yes | yes (writes of the sandbox) | yes |
| PIDs | cgroup `pids.current` | processes | sandbox threads, not processes | yes |
| Disk | `docker system df`: writable layer + home volume, image size | yes | yes, without `/tmp` (in memory) | yes |
| Top processes | one `exec` that reads `/proc` in the den, on request | yes | yes | yes |
| VNC clients, forwarded port connections | the node's own counters | yes | yes | yes |
| Recording encoder CPU and memory | stats of the helper container | yes | yes | yes |
| Last activity | the den record | yes | yes | yes |

Node totals: host CPU, load, memory, disk of `$KNOLL_HOME`, network, and uptime from `/proc` on Linux. The engine (dockerd, containerd, shims) and Knoll itself show apart. macOS and Windows do not give the host CPU to Knoll: the UI says so.

GPU: the node shows no GPU values. Add them when a node has a GPU.

When the engine runs on the same Linux machine, Knoll reads the cgroup v2 files of the container. Else it calls the engine stats API. A remote engine always uses the API.

## No agent

Every metric in the list comes from outside the den. The top processes use one `exec` as root that reads `/proc` and writes nothing. It runs only when you open the list. It does not count as a use of the den. So there is no agent and no "Usage details" option.

## History

The node keeps the history in its SQLite store (`knoll.db`):

| Step | Kept |
|---|---|
| 10 s | 1 hour |
| 1 min | 24 hours |
| 15 min | 30 days |
| 1 h | 365 days (`--metrics-history-days`) |

A deleted den keeps its history for 7 days. Then the node deletes it.

Measured size: 34.6 MB for 100 dens and the node over one year (`TestMetricsSizeYear`).

## Cost

The collector runs every 10 s. It doubles the interval, up to 60 s, while a cycle takes more than half of it. It lists the containers every 5 minutes, and takes new dens from its store between lists: a list costs the engine much more CPU than the cgroup reads. Disk use comes from `docker system df` every 5 minutes, and 30 s after a new den starts.

## Settings

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `--metrics` | `KNOLL_METRICS` | `on` | `off`: no collection. The usage endpoints answer with no samples. |
| `--metrics-history-days` | `KNOLL_METRICS_HISTORY_DAYS` | `365` | Days of hourly history. |

## API

| Method | Path | Permission |
|---|---|---|
| GET | `/api/v1/metrics/current` (node, hub, relay) | `view` on the node; the list keeps the dens you can view |
| GET | `/api/v1/metrics/node?from&to&step` | `view` on the node |
| GET | `/api/v1/metrics/dens/{id}?from&to&step` | `view` on the den |
| GET | `/api/v1/metrics/dens/{id}/processes?limit` | `use` on the den |

The hub and the relay list all nodes. A node that does not answer adds one entry to `errors`, and the other nodes still list.
