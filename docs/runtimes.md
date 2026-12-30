# Runtimes

A runtime is where the dens of a node run. Each node offers two runtimes, and every runtime that runs is usable at the same time. One runtime is the **default**: new dens use it unless you pick another one when you create the den. You pick the default in the first-run flow, or later on the **Runtimes** page of a node. A change of the default does not touch existing dens.


| Runtime | Use it when |
|---|---|
| **Docker** | A Docker engine already runs on the machine, and you want dens in it |
| **Built-in (gVisor)** | You do not have Docker, or you want gVisor isolation without setup work |

From the CLI:

```sh
knoll runtime ls                       # the runtimes of the node, their state and their dens
knoll runtime default docker           # make Docker the default
knoll runtime default docker --endpoint unix:///path/to/docker.sock
knoll runtime default builtin          # install and start the built-in runtime when needed, then make it the default
knoll runtime default builtin --cpus 4 --memory 8g --disk 60    # macOS: size of the VM
knoll runtime start builtin            # start it without a change of the default
knoll runtime cancel                   # stop a running install or start of the built-in runtime
knoll runtime refresh docker           # ask Docker again, for example after you start it
knoll runtime stop builtin             # only the dens on it stop
knoll runtime remove builtin           # remove it and its data: the dens on it are lost
```

Add `--node <ref>` to change the runtimes of another node. You need the `manage` permission on that node.

Install, start and a `default` that must install or start first are node jobs: they wait in the job queue and show in the **Jobs** panel. While `knoll runtime default` or `install` shows the progress, Ctrl-C asks whether to cancel the install. If you answer no, the install goes on in the background. If you press Ctrl-C again, the command ends with exit code 130, and the install also goes on.

## Prepare a node

A den needs its image (`knoll/desktop` or `knoll/shell`) on its runtime. Knoll does not download or build an image unless you ask, or you set **Image updates** to Auto. You prepare a node once, with progress:

```sh
knoll node prepare                                  # the default runtime and both images
knoll node prepare --runtime builtin --images desktop,shell
knoll image ls                                      # the images of the default runtime
knoll image prepare desktop --runtime docker        # one image on another runtime
knoll image prepare all --source build              # build on the node, do not download
knoll job ls                                        # the jobs of the prepare
knoll image rm all                                  # remove the images that no den uses
```

In the UI, use the **Images** step of the first-run flow, the **Runtimes** tab of the node page (each runtime lists its images, with the Download → Load → Ready steps), or **Prepare** on a node with the **Not prepared** chip. The create dialog also offers Download or Build when the image of the selected runtime is missing.

| Source | What it does |
|---|---|
| `release` (default) | Downloads the image file of your Knoll version from the release (job `Download Desktop image`), checks the signature and the checksum, then loads it into the runtime (job `Load Desktop image`). A retry continues a failed download where it stopped. The desktop image is 276 MB, the shell image 45 MB. |
| `build` | Builds the image on the runtime from the Dockerfile in Knoll (job `Build Desktop image`). It downloads Ubuntu packages. The desktop image takes about 4 minutes, the shell image about 1 minute. The progress shows `Step N/M` and, after the first build, the time left. |

The setting **Image source** (`image_source`: `release` or `build`) selects the default source. When the release is not available (no network, the GitHub limit for requests without a token, a private fork without an update token, a development build), Knoll shows why and offers `build`. It never builds without your click. After a prepare, Knoll removes older versions of that image that no den uses.

### Jobs

Each long task of a node is a job: a runtime install or start, an image download, load or build, and an app update download. The jobs of a node run in order. One heavy job (runtime, load, build) runs per runtime at a time. Downloads run beside them.

- Open the **Jobs** panel with the button in the header. It shows the jobs of every node: running, queued, and finished in the last hour.
- **Cancel** stops a job and removes what it made: a canceled download deletes its partial file, and a canceled build removes the image layers that it made. Knoll deletes only what the job can name as its own. Containers and images that you make during the job stay, and a layer that you use or tag stays too.
- **Retry** queues a failed or canceled job again, with the failed and canceled jobs that it needs. The retry of an image load also runs its download again, because the file can be gone. If the download is not in the list any more, prepare the image again. Knoll refuses it when a newer job does the same work.
- From the CLI: `knoll job ls`, `knoll job cancel <id>`, `knoll job retry <id>`.

### Image updates

A new Knoll version can need new den images. The images of the older version stay usable: they show as **Outdated**, and new dens start from them. The setting **Image updates** (`image_update_mode`) decides what happens:

| Mode | What happens |
|---|---|
| Auto | After an app update, Knoll queues the update of each outdated image when the runtime is ready. When all jobs of this update ended, Knoll does not try again until the next version, also when an image failed or you canceled it: use **Update**. If Knoll stops before all jobs ended, the next start updates each image that is still outdated, also one that failed or that you canceled. |
| Ask (default) | The Runtimes tab of the node page shows "Den images have an update" with **Prepare everything**, and each outdated row has **Update**. |
| Off | The rows show "Outdated" only. **Update** stays in each row. |

Set both settings in **Settings → Updates**, or with `knoll settings set image_update_mode auto` and `knoll settings set image_source build`.

### Sources and licenses of the den images

The den images contain software of other projects, with its own licenses. Knoll does not change this software.

| Image | Contents | Source code |
|---|---|---|
| `knoll/shell` | Ubuntu 24.04 (`ubuntu:24.04`) and the Ubuntu packages of `images/shell/Dockerfile` | The Ubuntu archive: `apt-get source <package>`, or the page `https://packages.ubuntu.com/noble/<package>` |
| `knoll/desktop` | Ubuntu 24.04 and the Ubuntu packages of `images/desktop/Dockerfile` (XFCE, TigerVNC and others), and Firefox ESR from the Mozilla apt repository | Ubuntu packages: the Ubuntu archive, as above. Firefox ESR: `https://archive.mozilla.org/pub/firefox/releases/<version>esr/source/` |

- Most of these packages use the GPL, the LGPL, the MPL-2.0 or another free license. Firefox ESR uses the MPL-2.0.
- `/usr/share/doc/knoll-sources.txt` in each image lists each source package with its exact version, its binary packages and the address of its source code (the Launchpad page of that Ubuntu version, or the Firefox ESR source at Mozilla). It also has the written offer for the source code of the GPL and LGPL software. The image build writes it after the last package install. After `apt-get install` in a den, `sudo knoll-sources` writes it again. See [Licenses](licenses.md#source-code-of-the-gpl-and-lgpl-software).
- Each image contains the license file of each of its packages: `/usr/share/doc/<package>/copyright`. The full texts of the common licenses (GPL, LGPL, MPL-2.0 and others) are in `/usr/share/common-licenses/`. To read a license file, run `docker run --rm --entrypoint cat knoll/desktop:<imgver> /usr/share/doc/<package>/copyright`. The page of each Ubuntu package also links to its copyright file.
- The Firefox ESR package of Mozilla has no copyright file, so Knoll adds `/usr/share/doc/firefox-esr/copyright`. Firefox shows the licenses of all its parts at `about:license`.
- The images keep no other documentation: no other files in `/usr/share/doc`, no man pages and no info pages. `apt-get install` in a den also installs only the copyright files of the new packages (`/etc/dpkg/dpkg.cfg.d/knoll-docs`).
- To list the packages and their versions in an image, run `docker run --rm --entrypoint dpkg-query knoll/desktop:<imgver> -W`.
- The Dockerfiles in `images/` are the build recipes. `knoll image prepare all --source build` builds the same images from them.

## Isolation: runc and gVisor

Each den uses one OCI runtime:

| OCI runtime | Isolation |
|---|---|
| `runc` | A normal container. Processes in the den use the kernel of the host (or of the Docker VM). |
| `runsc` (gVisor) | An application kernel between the den and the host kernel. A process in the den talks to gVisor, not to the host kernel. |

The default is `auto`: `runsc` when the runtime has it, else `runc`. To set it for one den, use `knoll den create --isolation runsc`, or the **Isolation** select of the create dialog. To set the default of a runtime, use the **Default isolation** select on its card (shown when the runtime has `runc` and `runsc`), or `knoll runtime isolation docker runsc`. The choice of the runtime wins over the node setting (`knoll serve --runtime`). `auto` removes the choice of the runtime.

Use gVisor for dens that run code you do not trust, for example code that an AI agent writes or downloads.

### Terminals in gVisor dens

The terminal of a gVisor den needs the programs `script` (util-linux) and `stty` in the den. The Knoll images have them. In a den from your own image without them, the result depends on the engine:

- **OrbStack:** Knoll refuses the terminal, because a terminal in a gVisor den can block OrbStack 2.3.2. Install util-linux in the den, for example with `knoll den exec`. Or clone the den to the built-in runtime: `knoll den clone <den> --runtime builtin`.
- **Other engines:** the terminal works, but `tty` can print "not a tty".

This does not change `docker exec -it`. On OrbStack 2.3.2, do not use it with a gVisor den. Use `knoll den shell`.

## Docker

Knoll looks for a Docker engine in this order:

1. `DOCKER_HOST`
2. The current `docker context`
3. The usual sockets: `/var/run/docker.sock`, `~/.docker/run/docker.sock`, `~/.orbstack/run/docker.sock`, `~/.colima/default/docker.sock`, `~/.rd/docker.sock`, and on Windows `npipe:////./pipe/docker_engine`

A `DOCKER_HOST` without a scheme is a TCP address, as in the Docker CLI: `localhost:2375` is `tcp://localhost:2375`. The path of a socket or a pipe needs its scheme, for example `unix:///var/run/docker.sock`. When Knoll cannot use the value, it tries the other endpoints, and the Docker card shows the error. `DOCKER_CERT_PATH` applies to each `tcp://` endpoint, and not to sockets, named pipes and the built-in runtime. If its certificates are missing, `tcp://` endpoints do not work.

If nothing answers, the Docker card shows **Not running**, buttons that open the download pages of Docker Desktop, OrbStack, Colima and Rancher Desktop, and **Use Built-in**. The arrow next to **Not running** shows the raw error, with a copy button. To use another endpoint, select the gear icon, or run `knoll runtime default docker --endpoint ...`.

Docker can run dens with `runsc` only when gVisor is in that engine. Knoll can add it for you: see [Add gVisor to Docker](#add-gvisor-to-docker). Without `--overlay2=none` in the `runsc` arguments of an engine that you set up yourself, changes outside `/home/knoll` are lost when a den stops.

### Dens in another engine

Knoll knows which engine has the container of each den. When another engine answers, for example because `config.json` lost the custom endpoint, the containers of the dens are not there. Knoll does not read this as "removed". It keeps these dens and deletes nothing:

- The den shows **In another engine**, with a text that says that its container is not in the engine that Knoll uses now. Start, stop, commands, files, settings and delete answer with the same text. You can still take access away: disable or delete a port, stop or delete an entrance, and detach secrets.
- The Docker card shows how many dens are in another engine, and the last endpoint of that engine. `knoll runtime ls` shows the same. The endpoint shows only on the computer of the node: a team member asks the operator of the node.
- `knoll den ls` shows `stopped: in another engine`.

What to do:

1. If the engine still exists, use it again. Select **Use this endpoint** on the card, or run `knoll runtime refresh docker --endpoint <endpoint>`. The dens then have their true state again. A restart of Knoll is not necessary.
2. If the engine was reset or removed, the containers are gone. Delete the den in the UI and select **Remove from Knoll only**, or run `knoll den rm --forget <den>...` for one or more dens.

**Remove from Knoll only** deletes the entry of the den in Knoll, with its ports and entrances, and closes the connections to it. It deletes no files. Secret values stay in the den, so change them at their source when that engine still exists. If its engine is used again, the den comes back as a den of this computer only, not in the team, and without its ports, entrances and stored environment. A den with **Delete when stopped** comes back without this setting, so Knoll does not delete its files. Its activity log stays, with its entries and its settings. The same applies to a den that you delete while no engine answers, with one difference: a den with **Delete when stopped** keeps this setting, so Knoll deletes it with its files when its container does not run. Knoll refuses **Remove from Knoll only** for a den that it can delete.

When the engine in use stops and another engine answers, for example during a restart of the Docker app, Knoll uses that other engine. It tries the first engine again at most every 30 seconds. When the first engine answers, Knoll does this:

- **No den is in the other engine:** Knoll goes back to the first engine. The dens then have their true state again.
- **The other engine has a den, or a den is being created there:** Knoll stays there. The Docker card shows how many dens are in the first engine. Select **Use this endpoint** to go back.

Knoll does the same when the engine of the current Docker context did not answer and another engine did. To your custom endpoint and to `DOCKER_HOST`, Knoll always goes back, also when the other engine has dens. If you select an endpoint, Knoll stays there. A change of the Docker context has no effect while the engine in use answers.

**Check again** on the Docker card, `knoll runtime refresh docker` and `knoll runtime default docker` obey the same rule. When the engine in use has dens, Knoll stays there, also when an engine that comes first in the order answers. Your custom endpoint and `DOCKER_HOST` still win when they answer. When the engine in use has no dens, Knoll goes to the first engine that answers. To go to another engine that has dens, select **Use this endpoint**, or add `--endpoint <endpoint>` to the command.

Knoll keeps the engine that it goes back to in memory. After a restart of Knoll, it looks for an engine in the usual order: the custom endpoint, `DOCKER_HOST`, the Docker context, then the usual sockets. If it finds the wrong engine, select **Use this endpoint** on the Docker card. An image download or build, a clone and a gVisor setup end in the engine where they started.

An engine stays the same engine after a restart, an update of Docker, the setup of gVisor and a change of the socket path. It is another engine after a factory reset, and after a change of its storage driver. For example, the switch of Docker Desktop to the containerd image store hides all containers. Switch back to see them again.

Podman gives no fixed identity. When a container is missing there, Knoll cannot know if it was removed, so it always says that the container is not in the engine in use.

Dens from Knoll 0.3.1 and older have no saved engine. Knoll saves it when it sees their containers. If the container of such a den was removed before the update, use **Remove from Knoll only**.

### A runtime that does not answer

A runtime can take calls and not answer them. Examples are a Docker app that hangs, and an SSH tunnel whose other end is gone. Knoll waits only some seconds for it. The dens of the other runtime, the den list and the node page continue to work.

- When the last answer is less than 30 seconds old, the runtime is only slow, for example during the load of a large image. Its dens keep the state that Knoll knows.
- After that, its dens show `stopped` with the text "The Docker runtime does not answer." This is not their real state, and Knoll does not save it. Start, stop, delete and other calls on them answer with the same text at once, and they change nothing.
- The Docker card shows **No answer**, with the time of the last answer. `knoll runtime ls` shows `does not answer`.
- The same applies when Docker answers with an error, for example while the Docker app starts or is paused. On the computer of the node, the card shows this error.
- A running image download, build or load goes on.
- If only one container does not answer, the other dens work. If Knoll does not know that container yet, its den does not show until the next start of Knoll.

What to do:

1. Wait. Knoll asks the runtime again every few seconds. When it answers, the dens have their real state again after about 10 seconds, or about 30 seconds after a lost connection. A restart of Knoll is not necessary.
2. If it stays so, restart Docker, or connect the tunnel again. For the built-in runtime, stop it and start it again.
3. If Docker is at another endpoint now, select the gear icon on the Docker card, or run `knoll runtime refresh docker --endpoint <endpoint>`.

While Knoll installs, starts, stops or updates a runtime, a delete of its dens answers "The runtime starts or stops now." and changes nothing. Wait until this ends, then delete the den again.

While Docker or the built-in runtime does not answer, Knoll deletes none of its dens, also not a temporary den or a den of a removed link. Knoll deletes these two kinds itself when the runtime answers. For other dens, try the delete again then. If the runtime does not come back, run `knoll den rm --forget <den>`. This removes the den from Knoll only.

A runtime that did not answer can look like a runtime that is off, because the system then refuses new connections. So Knoll continues to say "does not answer" until the runtime gives an answer, you select its endpoint, you stop or start the built-in runtime in Knoll, or its socket is gone.

CAUTION: A restart of Knoll, or a change of the node name or of the default isolation, forgets that a runtime did not answer. After that, do not delete a den before its runtime answers again. If you do, Knoll can remove the den from Knoll only, and the den comes back later as a den of this computer, without its team and ports.

Knoll stays in a Docker engine that has dens and does not answer. If that engine has no dens, Knoll looks for another one. If the engine does not answer when Knoll starts and another engine answers, Knoll uses the other one. It goes back by the rules in [Dens in another engine](#dens-in-another-engine).

### Add gVisor to Docker

On the **Runtimes** tab, the Docker card shows **Add gVisor** when Knoll knows the kind of Docker engine and the engine has no `runsc`. You need the `manage` permission on the node.

```sh
knoll runtime gvisor add        # asks first: Docker restarts, and its running containers restart
knoll runtime gvisor update     # when this Knoll pins a newer gVisor release
knoll runtime gvisor remove     # removes only the runsc runtime that Knoll added
```

Each action is a node job (`Add gVisor to Docker`) with these steps: download the pinned gVisor release (checksum checked, shared with the built-in runtime), place `runsc`, add `runtimes.runsc` to the daemon config (all other keys stay, and the old file goes to `<config>.bak-knoll`), restart Docker, wait for Docker, and start a test container with `runsc` from a `knoll/shell` or `knoll/desktop` image. During the job, the node uses only the Docker endpoint that restarts: another engine that answers on the same machine (for example Docker Desktop next to a Docker Engine in WSL) does not count. If a step after the config change fails, for example Docker does not start with the new config, Knoll puts the old config back and restarts Docker again. Knoll uses the same `runsc` arguments as the built-in runtime: `--platform=systrap --overlay2=none --allow-suid`.

| Docker engine | How Knoll finds it | Config that Knoll changes | Where `runsc` goes | Restart |
|---|---|---|---|---|
| OrbStack (macOS) | `docker info` says `OrbStack` | `~/.orbstack/config/docker.json` | `~/.orbstack/knoll-gvisor/<release>/` | `orbctl restart docker` |
| Docker Desktop (macOS, Windows with WSL 2, a WSL distribution) | `docker info` says `Docker Desktop` | `~/.docker/daemon.json` of the user (on WSL: of the Windows user) | `~/.docker/knoll-gvisor/<release>/`, which the Docker Desktop VM sees under `/host_mnt` (macOS) or `/mnt/host/<drive>` (WSL 2) | `docker desktop restart` (in a WSL distribution: the `docker.exe` of Windows, because the `docker desktop` command of the distribution looks for Docker Desktop for Linux) |
| Docker Engine on Linux | the `dockerd` process of the socket, in `/proc` | its `--config-file` (default `/etc/docker/daemon.json`) | `/usr/local/lib/knoll/gvisor/<release>/`, owned by root | `systemctl restart <unit of dockerd>` |
| Colima | the socket is in `~/.colima/<profile>/` | the `docker` key of `~/.colima/<profile>/colima.yaml` | `~/.colima/knoll-gvisor/<release>/` | `colima restart <profile>` |
| Lima | the socket is in `~/.lima/<instance>/` | `/etc/docker/daemon.json` in the VM | `~/.lima/knoll-gvisor/<release>/` | `systemctl restart docker` in the VM |
| Rancher Desktop (macOS, Linux) | the socket is `~/.rd/docker.sock` | `/etc/docker/daemon.json` in the VM, and a provisioning script in `override.yaml` that writes it at each start | `~/.rd/knoll-gvisor/<release>/` | `rc-service docker restart` in the VM |

On Linux, the root steps go through the [root helper](security.md#the-root-helper): it accepts only the config and the unit of the running `dockerd`, and only a `runsc` runtime of Knoll. Without the helper, the first job sets it up (one password prompt on the desktop, none with `sudo -n`).

Knoll does not offer the actions in these cases. The card says why:

- The engine has `runsc` that you set up: the card says that Knoll does not change it.
- Rootless Docker (Linux, or the default Lima `docker` template): gVisor needs a Docker that runs as root.
- Docker Desktop with the Hyper-V backend, or Docker Desktop for Linux: Knoll has no tested path for `runsc` in its VM.
- `dockerd` does not run as a systemd service, or a tool (`orbctl`, `docker`, `colima`, `limactl`, `rdctl`) is missing.

For any other Docker engine, the card shows "To use gVisor here, add the runsc runtime to the Docker daemon" with a link to <https://gvisor.dev/docs/user_guide/install/>.

The node keeps what it installed in `config.json` (`docker_gvisor`: setup, version, path of `runsc`, config). When a new Knoll pins a newer gVisor release, the card shows **Update gVisor**.

The runner changes only containers with its own labels (`knoll.managed=true` and its node id). It does not touch your other containers.

## Built-in runtime

Knoll downloads, installs and runs the built-in runtime itself. Every download has a checksum check. Up to three files download at the same time, and a stopped download continues where it stopped. The runtime keeps its data under `~/.knoll/engine/` and uses `runsc` by default (`runc` is also available). Knoll starts `runsc` with `--overlay2=none` and `--allow-suid`: files outside `/home/knoll` stay after a stop, and `sudo` works in a den. Knoll updates these arguments in an existing install when Knoll starts and when the runtime starts. Running dens keep running. A den that started before the update shows "Restart this den so that sudo works in it." with a **Restart** button.

| OS | How it works | Needs |
|---|---|---|
| macOS | A small Debian VM on Apple Virtualization.framework, managed through Lima. The VM runs Docker Engine with `runsc`. The VM has no access to your files. | macOS 13 or later, Apple silicon or Intel. About 3 GB of disk. Defaults: 4 CPUs, 4 GB memory, 40 GB disk. |
| Linux | A static Docker Engine and `runsc` as the system service `knoll-engine.service`, with its own socket, bridge network (`knoll0`), nftables table and data folder. Other engines on the host stay as they are. | x86_64 or arm64 with systemd and `nft`. Root access one time, for the install. About 600 MB of disk. |
| Windows | A WSL2 distribution `knoll-engine` (Alpine with Docker Engine and `runsc`). It has no Windows drive mounts and no Windows interop. Docker listens on `127.0.0.1` with mutual TLS. | Windows 10 or 11 with WSL2 (`wsl --install`). About 1 GB of disk. CPU and memory come from the WSL2 settings. |

The card of the built-in runtime shows each need as a chip: green when this machine has it, red when it does not, grey when Knoll cannot tell. On macOS you set the CPUs, memory and disk of the VM on the card. On Linux and Windows the runtime uses the whole machine, and the card shows the CPUs, memory and free disk of the machine.

During an install, the card shows a bar with one part for each step. A download part fills with its bytes, and a done part gets a check. Hold the pointer on a part to see its name and size. Under the bar, one line shows the downloaded MB, the speed and the time left. Select the × next to the bar to cancel. The downloads stay, so the next install continues from them.

On Linux, the root steps of the install go through the [root helper](security.md#the-root-helper). Without the helper, the install sets it up first: one password prompt on the desktop, or none when `sudo -n` works. When nobody can answer the prompt, the card says so, with **Set up root access** (`knoll root-helper setup`).

### Versions and gVisor updates

The card of an installed built-in runtime shows the installed and the pinned version of each part: gVisor, Docker Engine, and Lima on macOS. Knoll reads the installed versions from `~/.knoll/engine/state/state.json`. A newer Knoll can pin a newer gVisor release. Then the card shows the gVisor line as `<installed> → <pinned>`.

Knoll updates gVisor only. Docker Engine and Lima versions are for information: a new pin of them does not change an installed runtime.

The gVisor update is a node job (`Update gVisor of the Built-in runtime`). The runtime must run. The steps:

1. Download the pinned gVisor release and check its SHA-512.
2. Put it in `/opt/knoll-engine/gvisor/<release>/`, next to the old release. Make sure that it answers `runsc --version` with the new release.
3. Switch `/opt/knoll-engine/bin/runsc`, the path in `daemon.json`, to a symlink to the new release with one rename. The first update first copies the old `runsc` and `gvisor-bin/` to `gvisor/<old release>/`.
4. Start a test container with `runsc` from a `knoll/shell` or `knoll/desktop` image.
5. Delete the old release.

If a step fails, or you cancel the job, Knoll points `bin/runsc` back to the old release. Docker does not restart, and `daemon.json` does not change: `dockerd` runs `runsc` from that path for each container. `runsc` runs its helpers from `gvisor-bin/` next to the target of the symlink, so `runsc` and its helpers always come from one release. Running dens keep running on the old release. The next start of a den uses the new release.

Where Knoll runs the root steps:

| OS | Root steps |
|---|---|
| Linux | On the host, through `pkexec` or `sudo -n`, as the install does |
| macOS | In the Lima VM, with `sudo` |
| Windows | In the WSL distribution, as root |

**Automatic update.** The setting `engine_auto_update` (default `on`) is the switch **Update gVisor automatically after a Knoll update** on the card. When it is on, the node checks one time when it connects to the running built-in runtime. If gVisor is older than the pin, the node waits until no den on the runtime is created, started or stopped (at most 30 minutes), then it starts the job. The node logs the result and keeps it in `config.json` (`builtin_gvisor_update`). The node tries one time for each Knoll version. A failure stays on the card with its reason. An update that you cancel counts too. If Knoll stops during the update, the next start does it again. The card shows **Update gVisor `<old>` → `<new>`** when the automatic update is off or failed.

CLI: `knoll settings set engine_auto_update off`. API: the engine actions `update_gvisor` and `set_auto_update` (`auto_update`) of `builtin`, and `Engine.versions` and `Engine.auto_update`.

### Turn the built-in runtime off

Start the node with `knoll serve --builtin-engine=off` (env `KNOLL_BUILTIN_ENGINE=off`, or `"builtin_engine": "off"` in `config.json`). Then the node never probes, installs, starts, upgrades or reloads the built-in runtime. It reads no file of `/etc/knoll-engine` and runs no `systemctl` for it. It uses only the Docker engines that you give it (`DOCKER_HOST`, a Docker context, the usual Docker sockets). The runtimes page shows "Built-in runtime: off (set by the node)".

Use it:

- For a test node on a host whose real Knoll already runs the built-in runtime: the test node must not change that runtime.
- For a host that manages its own engine, for example a Docker Engine with gVisor that you set up and update yourself.

## Clone a den to another runtime

A den stays on its runtime. To move its work to another runtime, clone it there, then remove the old den when the clone works:

```sh
knoll den clone dev --runtime builtin --isolation runsc
knoll den rm dev
```

On the same node, the clone gets the files inside and outside `/home/knoll`. Knoll copies the image and the files in the node, without compression. To another node of the team, add `--to <node>`: the copy goes through the relay with zstd compression. Between CPU architectures (an Apple silicon Mac and an x86_64 PC), only `/home/knoll` can go: add `--root-fs drop`, and the clone starts from the den image of the target runtime.

The source stops while Knoll copies it, then starts again. The stop takes about 10 seconds, plus the copy at disk speed, plus the start of the den. `--live` copies a running den without a stop. In the UI, open the den and select **Clone…**. See [Clone a den](cli.md#clone-a-den) for every option.

## Move a den with an archive

A clone needs both nodes in one team. To move a den to any other node, or to keep a copy of it, write it to an archive file and make a new den from the file:

```sh
knoll den export dev                       # dev.den.tar.zst: files inside and outside /home/knoll, settings
knoll den import dev.den.tar.zst --node other-node
```

On a node that is in a team, `knoll den import` and `knoll den create` ask if the den goes into a team or is local. `--team` and `--local` give the answer in the command. Team secrets cannot attach to a local den. See [Import into a team or as a local den](cli.md#import-into-a-team-or-as-a-local-den).

The archive has no attached secrets, forwards, entrances or routes, but it has the environment variables and the files of `/home/knoll`. Knoll checks each part of the archive before it uses it, but the archive is not signed: import only archives from people that you trust. See [Export and import a den](cli.md#export-and-import-a-den) and [Den archives are trusted input](cli.md#den-archives-are-trusted-input).

In the UI, select **Export…** on the den page, and **New den**, **Import an archive** on the Dens page:

<img alt="The New den dialog with Import an archive: the runner, the archive file, the name and the runtime" src="images/import-den.png" width="640">

## Advice for each OS

| Host | Recommended setup |
|---|---|
| Linux | The built-in runtime, or Docker Engine with gVisor installed. Both give `runsc`. |
| macOS | The built-in runtime, or OrbStack or Docker Desktop with **Add gVisor**. Without it, Docker Desktop, OrbStack, Colima and Rancher Desktop give `runc` only. |
| Windows | The built-in runtime (WSL2). Docker Desktop gives `runc` only. |
| Windows, as a server | Run Knoll inside a WSL2 distribution with Docker Engine and gVisor. Then the node is a Linux node. |

On a runtime without `runsc`, the node page shows a hint: the built-in runtime gives gVisor isolation.

## No runtime

Knoll starts without a runtime. The Nodes page then shows "No runtime on this machine" and a **Set up a runtime** button. A create gets the error `unavailable` until you set up a runtime.

Each den stays on the runtime it was created on. When a runtime stops, only its dens show as stopped, with an error that names the runtime. Start the runtime again to use them. See also [A runtime that does not answer](#a-runtime-that-does-not-answer).
