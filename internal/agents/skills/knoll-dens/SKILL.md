---
name: knoll-dens
description: Work in a Knoll den from the CLI or MCP. Create, clone, start, stop and remove dens, run commands and scripts, copy files in and out, read logs, resource usage and the activity log, open an interactive shell, forward ports and share HTTP links, and set tags. Use it for any task that runs code or tests in a den.
---

# Knoll dens

Load the `knoll` skill first if you do not know which node to use. In the examples, `dev` is the den name. A den name or id works in every command.

## Create and remove

```sh
knoll den create --kind shell --name dev --json
knoll den create --kind desktop --name desk --cpus 2 --memory 4g --json
knoll den create --kind shell --name dev --node build-box --prepare --json
knoll den ls --json
knoll den stop dev
knoll den start dev
knoll den rm dev --yes
```

- A task that needs a team secret needs a den in the team: add `--team TEAM`, or `--node` with the `ref` of a team node. Without them, `create` can make a local den on this machine, and it warns on stderr. `--local` makes a local den without the warning. MCP: give `node`. People in the team can see a team den, so ask the user before you make one.
- `create` waits until the den runs. `--no-wait` returns at once.
- `--prepare` gets a missing den image first. Without it, a missing image fails with `image_missing` and creates nothing.
- `stop` ends the programs. The files stay. `rm` deletes the den and all its files. Ask the user before you remove a den that you did not create. On a terminal, `rm` asks first: `--yes` skips the question.
- `rm --forget` is only for a den whose engine was reset or removed (`engine_other: true` in `den ls --json`). It removes the den from Knoll and deletes no files. Secret values stay in the den. If its engine is used again, the den comes back as a den of its own machine only, not in the team. Ask the user first.
- `start`, `stop`, `restart` and `rm` take several dens: `knoll den stop dev desk`. They go on after a failure and exit with a non-zero code. With `--json` and two or more names, `start`, `stop` and `restart` print an array of the dens that succeeded.
- `create --rm` makes a temporary den for a one-off task: any stop deletes it with its files, also the end of its main program. `restart` keeps it, but deletes it with its files if it does not start again. `stop` of such a den needs `--yes`. `set dev --rm=false` keeps it.

MCP: `create_den` (`delete_on_stop`), `clone_den`, `list_dens`, `start_den`, `stop_den`, `restart_den`, `set_delete_on_stop`, `delete_den`.

## Clone

```sh
knoll den clone dev --yes --json
knoll den clone dev --name dev-2 --runtime builtin --yes --json
knoll den clone dev --to build-box --root-fs drop --prepare --yes --json
knoll den clone dev --dry-run --json
```

- A clone is a new den with a new id and the name `<name>-copy` by default. It gets the files inside and outside `/home/knoll`, the port settings and the tags. It gets no forwards, entrances, routes or secrets.
- A running source stops for a short time during the copy. Without a terminal, add `--yes`. `--live` copies it while it runs, but files in `/home/knoll` can change during the copy.
- A source made with `--rm` is always copied while it runs: a stop would delete it. The clone does not get `--rm` from it: add `--rm` to `clone` for a temporary clone.
- `--to` picks the node of the clone, in the team of the den. `--node` selects the den. Between CPU architectures, add `--root-fs drop`: only `/home/knoll` is copied.
- `--dry-run` shows the plan and exits with code 1 when something blocks the clone. Each blocker names the next step.

MCP: `clone_den`. It waits until the clone runs. A blocker fails the call without a change and names the tool that fixes it.

## Run commands

```sh
knoll den exec dev -- ls -la /home/knoll
knoll den exec dev --sh 'cd /tmp && git clone https://github.com/example/repo && make test'
knoll den exec dev --timeout 1800 --sh 'make build'
echo "data" | knoll den exec dev -i -- tee /tmp/input.txt
knoll den exec dev -u root -- apt-get install -y jq
```

- The exit code of the command is the exit code of `knoll den exec`.
- `--sh` runs the script with `/bin/bash -lc`. Use it for pipes, `&&` and redirects.
- To start a server that keeps running, put it in the background: `--sh 'nohup npm run dev >/tmp/dev.log 2>&1 &'`.
- `knoll den shell dev` opens an interactive shell. An agent without a terminal must use `exec`.

MCP: `exec` with `command` (a list, no shell) or `script` (bash). A non-zero exit code is in the result, not a tool error. The default timeout is 120 seconds, the maximum is 3600.

## Files

A den path is `<den>:<path>`. A relative path is under `/home/knoll`.

```sh
knoll den cp ./src dev:project/
knoll den cp dev:/tmp/report.txt ./report.txt
knoll fs ls dev:project --json
knoll fs stat dev:/etc/hosts --json
knoll fs mkdir dev:/tmp/out
knoll fs mv dev:/tmp/a.txt dev:/tmp/b.txt
knoll fs rm -r dev:/tmp/out
knoll fs du dev:project --json
```

- Add `--root` to act as root. Through a relay, `--root` needs `manage` on the den.
- `-` as the source or destination of `knoll den cp` is standard input or output (files only).

MCP: `read_file`, `write_file`, `list_files`, `stat_file`, `make_dir`, `move_path`, `delete_path`. They take absolute paths. If one fails with `forbidden` and `permission_denied`, call it again with `as_root: true`.

## Logs

```sh
knoll den logs dev --tail 200
```

These are the container logs. For the logs of your own program, read its log file with `exec`.

## Resource usage

```sh
knoll den stats dev --json
knoll den stats dev --range 24h --processes
knoll node stats --json
knoll stats --sort memory
```

- `den stats` shows CPU (cores and % of the limit), memory, network, block IO, PIDs and disk. `--range 1h|24h|7d|30d|1y` adds the average and the highest value. `--processes` adds the top processes (needs `use`).
- `knoll stats` lists the running dens of every node, like `docker stats`. Add `--watch` to refresh every 2 seconds.
- Read the notes: they tell how a metric differs on this den, for example in gVisor.

MCP: `get_den_usage` (with `range` and `processes`), `get_node_usage`.

## Activity log

```sh
knoll den activity dev --since 2h
knoll den activity dev --kind commands,file.upload --json
knoll den activity dev --follow
knoll den activity status dev
```

- The log shows who did what in a den: lifecycle, commands, files, ports, display and secrets. Your own calls show as `CLI` or `agent:<name>`.
- `--detailed` adds input entries (typed text, clipboard). It needs `manage`. Detailed mode is off by default. Do not turn it on unless the user asks: `knoll den activity mode dev detailed --yes`.
- `knoll den activity export dev --format csv` saves the log. `knoll den activity verify dev` checks that no entry changed.

MCP: `get_den_activity` (with `since`, `group`, `actor`, `query` and `detailed`).

## Ports

```sh
knoll den ports dev --json
knoll den ports enable dev 3000 --http --name web
knoll den ports url dev 3000
knoll den ports url dev 3000 --via relay
knoll den forward dev 3000
knoll den ports disable dev 3000
```

- `ports` shows the enabled ports and, in `listening`, the ports with a listener that are not enabled.
- `ports url` enables the port, marks it HTTP and prints a link that needs no other sign-in. Give it to the user, or fetch it. It expires after a day without use. `--via relay` makes a link through the relay, for a person on another machine. On a relay with a routes host, that link is a secret link on the routes host (as **Relay** in the UI): apps with absolute paths, cookies and redirects work. `--keep-path` keeps `/f/<team>/<name>` in the path of the app.
- `forward` makes `localhost:3000` on this machine reach port 3000 of the den. The local Knoll hub listens, so the user sees it in the UI. It ends with the command (Ctrl-C). `--persist` keeps it in the hub.
- `knoll den forwards` lists the forwards. `forwards stop|start|rm <id>` stops, starts or ends one. `forwards edit <id>` changes it (port, bind, mode, idle timeout, access, route options). `--into <den>` lists the forwards that open inside that den.

MCP: `list_ports`, `enable_port` (`http: true`), `open_port_url` (`via`, `keep_path`), `disable_port`, `remove_port`, `forward_port`, `create_entrance`, `list_forwards`, `start_forward`, `stop_forward`, `update_entrance`, `remove_forward`. A public route or a relay port needs `confirm` = the den name: ask the user first. Prefer `open_port_url` for a web app: it needs no local port.

## Tags

```sh
knoll den tag dev
knoll den tag dev --add ci --remove old
```

Tags exist only on relay dens. Permission rules can match `den-tag:<tag>`.

## Secrets

Use the `knoll-secrets` skill. In short: `knoll den create --secret-env DB_PASSWORD=db-password` or `knoll den secrets dev --secret-env DB_PASSWORD=db-password`, then stop and start the den.

## When something fails

| Error | Do this |
|---|---|
| `image_missing` | Run `knoll node prepare --json --yes`, or create with `--prepare`. |
| `forbidden` | Your role or a rule does not allow it. Ask a manager of the team. |
| `quota_exceeded` | Remove dens that you created and do not need. |
| `engine_other` | Nothing is lost: the container is in another engine than the one in use. Do not delete the den or make it again. Run `knoll runtime ls`, show the user the last endpoint, and ask. `knoll runtime refresh docker --endpoint <endpoint>` selects that engine. |
| Exit code 124 or a timeout | Give a larger `--timeout`, or run the job in the background and read its log. |
| `not_found` for the den | Run `knoll den ls --json`. |
| `several nodes have a den` | The error lists each den with its node. Choose the correct one and give `--node <ref>`. The error says when the den id is sufficient. |
| `did not answer and can have a den with the same name` | A node or a relay is offline, so the name is not sure. Make sure that the den and the node in the error are the ones that you want, for example with an id from an earlier result. Only then use the id or `--node <ref>` from the error. If you are not sure, ask the user. |
