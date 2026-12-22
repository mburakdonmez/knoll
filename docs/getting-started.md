# Getting started

This page takes you from nothing to a running den. Then it connects an AI agent and a relay. Each part takes about 5 to 15 minutes. The download of the den images adds a few minutes, one time per node.

## 1. Install Knoll

Pick one:

- **Desktop app.** It runs Knoll in the background and keeps the `knoll` command on your PATH. See [Desktop app](desktop-app.md).
- **CLI only.** It is one binary. Use it on servers, or when you do not want the app.

Get the files from the [Releases page](https://github.com/mburakdonmez/knoll/releases). Downloads need no GitHub account or token.

### Desktop app

| OS | File | Install |
|---|---|---|
| macOS 11 or later | `Knoll-<version>-macos-universal.dmg` | Open the `.dmg` and drag Knoll to Applications. Or use Homebrew (below). |
| Windows 10 or 11 | `Knoll-<version>-windows-amd64-setup.exe` | Run the installer. It installs for your user only. |
| Debian, Ubuntu | `knoll_<version>_amd64.deb` | `sudo apt install ./knoll_<version>_amd64.deb` |
| Other Linux | `Knoll-<version>-linux-x86_64.AppImage` | `chmod +x` the file, then start it |

The apps are not signed yet. On macOS, if Gatekeeper says that Knoll is damaged or cannot be opened, run `xattr -dr com.apple.quarantine /Applications/Knoll.app`. On Windows, SmartScreen can show a warning: select **More info**, then **Run anyway**.

### Homebrew (macOS and Linux)

```sh
brew tap mburakdonmez/knoll
brew trust mburakdonmez/knoll                     # once: Homebrew asks you to trust a third-party tap
brew install --formula mburakdonmez/knoll/knoll   # the CLI
brew install --cask mburakdonmez/knoll/knoll      # the desktop app (macOS)
```

`brew uninstall` keeps your data in `~/.knoll`. `brew uninstall --zap --cask knoll` deletes it.

### Installer scripts (CLI only)

The scripts download the archive for your OS and CPU from the latest release and make sure that its SHA-256 matches `SHA256SUMS`. They need no token and no admin rights.

```sh
# macOS and Linux: installs to ~/.local/bin
curl -fsSL https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh | sh
```

```powershell
# Windows: installs to %LOCALAPPDATA%\Knoll\bin and adds it to the user PATH
irm https://github.com/mburakdonmez/knoll/releases/latest/download/install.ps1 | iex
```

To install an archive that you downloaded, use `--from-file` (`-FromFile` on Windows), for example `sh install.sh --from-file ./knoll_0.3.0_linux_amd64.tar.gz`. All installer options are in the [CLI reference](cli.md#install).

### Build from source

You need Go 1.26 or later and [Bun](https://bun.sh):

```sh
git clone https://github.com/mburakdonmez/knoll.git
cd knoll
make build              # writes bin/knoll
make desktop            # optional: writes bin/knoll-desktop and bin/knoll
```

## 2. Start Knoll

The desktop app starts Knoll for you. Without the app, run:

```sh
knoll serve
```

The output shows the local address, `http://127.0.0.1:7777` by default. To open the UI in your browser, run this in a second terminal:

```sh
knoll ui --open
```

The local UI and API listen on `127.0.0.1` only. They need the local token from `~/.knoll/local-token`. `knoll ui` adds it to the URL for you.

## 3. Prepare the node

A runtime is where dens run. A den also needs its image on the runtime. On the first start, the UI shows a short setup flow. Each step has **Back** and **Skip**.

1. **Runtime.** Choose a runtime: Docker if it already runs on the machine, else the built-in runtime.
2. **Images.** Keep Desktop and Shell selected. Keep **Download** (276 MB for Desktop, 45 MB for Shell), or select **Build locally**. Select **Prepare**. The jobs show with their progress, speed and time left.
3. **Relay.** Optional: connect to relays. You can do this later.
4. **Done.**

The **Jobs** button in the header opens a panel with every running, queued and recent job, with Cancel and Retry.


From the CLI:

```sh
knoll node prepare --runtime docker     # an existing Docker engine, and both images
knoll node prepare --runtime builtin    # the gVisor runtime that Knoll installs, and both images
knoll runtime ls
knoll image ls
```

The built-in runtime needs about 600 MB (Linux), 1 GB (Windows) or 3 GB (macOS) of disk. See [Runtimes](runtimes.md) for what each option does.

## 4. Create a den

In the UI, open **Dens** and select **New den**. Choose the runner (the node), then the runtime and the kind. From the CLI:

```sh
knoll den create --kind desktop --name demo
knoll den create --kind shell --name dev --cpus 2 --memory 4g
knoll den ls
```

A den starts in seconds when its image is ready. If the image is not ready, the create stops and shows two commands that prepare it: download (`--source release`) or build on the node (`--source build`). Or use `knoll den create --prepare --source release`. With more than one node, add `--node <name or ref>`. To use another runtime than the default, add `--runtime builtin` or `--runtime docker`.

## 5. Use the den

In the UI, a den page has these tabs:

| Tab | What it does |
|---|---|
| Display | The desktop over VNC. Switches: Scale to fit, View only, Sync clipboard, Auto-reconnect (Knoll keeps your choice). Buttons: Ctrl+Alt+Del, Pop out (the screen in its own window), and More → Clipboard…. Desktop dens only. See [the display](#the-display). |
| Terminal | A `bash -l` shell as user `knoll` |
| Files | A file browser that starts in `/home/knoll`. Open, preview and edit text files, download files and folders (`tar.gz` or `zip`), upload files and folders (drag and drop works), make, rename, move, copy and delete. With `manage`, "As root" acts as root. |
| Logs | The container logs |
| Run command | Run one command and see its output and exit code |

The address of the page has the selected tab, for example `/dens/<node>/<den>/logs`. So a reload keeps the tab, and **Back** returns to the tab before. An address without a tab opens the first tab. On the web UI of a relay, a bookmark opens the same tab. The local UI gives access to one browser tab only, so a bookmark does not work there.


From the CLI:

```sh
knoll den shell demo                     # interactive shell
knoll den exec demo -- ls -la            # one command, the exit code passes through
knoll den cp ./notes.txt demo:/tmp/      # copy a file in
knoll den screenshot demo -o demo.png    # desktop dens only
knoll den stop demo                      # files stay
knoll den start demo
knoll den rm demo                        # asks, then removes the den and its files
```

Inside a den you are user `knoll` with passwordless `sudo`, in `/home/knoll`, on Ubuntu 24.04.

### The display


- **Sync clipboard** copies text both ways. Text that you copy on this machine goes to the den when the display gets the focus or the pointer. Text that you copy in the den goes to this machine at once. In **View only**, text goes only from the den to this machine. A browser can block the clipboard: then the display shows a hint. Allow clipboard access for the site, or use **More** → **Clipboard…**.
- **Auto-reconnect** is on by default. When the connection drops, the display tries again after 1 s, then waits twice as long each time, up to 30 s. It shows "Reconnecting… (attempt N)" and **Cancel**. It stops when the den stops or the display refuses the password.
- **Pop out** opens a window with only the screen. Its title is the den name. Move the pointer to the top of the window to see the controls. The den page then shows "Shown in a separate window" and **Bring back**. Only one window shows the screen at a time. To bring the screen back, close the window or select **Bring back**. In a browser, allow pop-ups for the site.
- On a narrow window, the switches move into the **More** menu.


## 6. Connect an AI agent

Add `knoll mcp` to your MCP client:

```json
{
  "mcpServers": {
    "knoll": { "command": "knoll", "args": ["mcp"] }
  }
}
```

The agent can then create dens, run commands, read and write files, take screenshots and use the mouse and keyboard. See [Agents and MCP](agents-mcp.md).

## 7. Reach your nodes from anywhere

A relay connects you and your team to your nodes from any place. You can run a relay yourself, or use a relay that someone runs for you.

1. Start a relay on a server. The fastest way is Docker Compose:

   ```sh
   docker compose -f deploy/compose/relay.yml up -d
   ```

   For HTTPS and other setups, see [Self-hosting](self-hosting.md).

2. Open the relay URL in a browser and sign up. You get a first team.

3. On each node, sign in and link the node to your team:

   ```sh
   knoll login --relay https://relay.example.com
   knoll link add
   ```

   Or, without a sign-in on the node: run `knoll pair` on a signed-in machine (or select **Add a node** in the relay UI). Then run the printed `knoll link add --relay ... --code ...` command on the node.

4. Open the relay URL in a browser. The node shows on the Nodes page, and its dens on the Dens page.

The node opens the connection to the relay, so the node needs no open ports. See [Relay](relay.md).

## Next steps

- Invite people and set rules: [Teams and permissions](teams-and-permissions.md)
- Sign in from scripts and CI: [Authentication](authentication.md)
- Every command: [CLI reference](cli.md)
