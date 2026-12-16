# Screenshots and screen recording

Take screenshots of a desktop den and record its display to a video file. A recording on the node keeps running when you log out, close the browser or turn off your Mac.

## Quick start

1. Open a desktop den and select **Record**.
2. Select **On the node** and keep the default folder.
3. Select **Start recording**. A red **REC** mark shows on the display, in the Jobs panel and in the notch view.
4. Select **Stop**. The file is on the **Recordings** tab.





CLI:

```
knoll den record my-desk                 # on the node, default folder
knoll den record ls my-desk
knoll den record stop my-desk rec_0123456789ab
knoll den record download my-desk rec_0123456789ab -o demo.mp4
```

## Where a recording goes

| Where | Who writes the file | It stops when | Choose the path |
|---|---|---|---|
| On the node | The node, as a node job | You stop it, a limit is reached, or the den stops. A restart of the node does not stop it (see below). | A folder on the node: the default folder or an allowed folder |
| On this machine | Your local Knoll (desktop app or `knoll serve`) | You stop it, a limit is reached, the den stops, or the local Knoll stops | Desktop app: the save dialog. Browser on a local Knoll: the folder picker. |
| In this browser | The browser tab | You stop it or close the tab | The browser save dialog, or a download at Stop |

"On this machine" survives a closed browser window, but your machine must stay on. "In this browser" shows only when the browser talks to a relay and no local Knoll runs.

**Node restart:** when the node stops (an upgrade, `systemctl restart`, a reboot), the current file ends cleanly. When the node starts again and the den runs, the recording continues in a new file `<name>.part2.mp4`, then `.part3.mp4` and so on. The **Recordings** tab shows all parts.

## Folders on the node

- The default folder is `$KNOLL_HOME/recordings`. Each den writes into a subfolder with its name.
- Owners and managers of the node add more folders on the node page, **Settings**, **Recording folders** (CLI: `knoll node folders add <node> <path>`; API: `PUT /api/v1/record/folders`). Each folder must exist on the node.
- A recording or a screenshot on the node goes only into the default folder, an allowed folder, or a subfolder of them. Other paths get 403 with the list of allowed folders. Symbolic links that point out of an allowed folder are refused too.
- The files belong to the user that runs the node service.
- File name: `{den}-{date}-{time}` by default. You can use `{den}`, `{date}` and `{time}` in your own name. Knoll never replaces a file: it adds `-1`, `-2` and so on.


## Options

| Option | Default | Values |
|---|---|---|
| Format | MP4 (H.264) | MP4, WebM (VP9) |
| Frame rate | 15 | 1 to 30 frames a second |
| Size | 100 % | 25 % to 100 % (UI: 100, 75, 50 %) |
| Max duration | none | stops the recording after this time |
| Max size | none | stops the recording at this file size |

No audio: den desktops have no audio source.

MP4 files are fragmented MP4. Every player that plays MP4 plays them. A file that a crash cut stays playable up to the last second before the crash.

## Screenshots

The camera button on the display has three choices:

- **Copy to clipboard**: a PNG in the clipboard.
- **Save to this machine…**: a PNG file. Desktop app: the save dialog. Browser: the folder picker of the local Knoll, or a download.
- **Save on node…**: a PNG in a folder on the node (same folder rules as recordings).

CLI: `knoll den screenshot my-desk -o shot.png`, or `--remote <folder>` to save on the node.

## Permissions

| Action | Needs |
|---|---|
| See a screenshot (also the notch thumbnails) | `view` on the den |
| Record, stop, download or delete a recording, save a screenshot on the node, browse node folders | `use` on the den |
| See the recording folders of a node | `view` on the node |
| Change the recording folders of a node | `manage` on the node |

The rules are the same through a relay. A viewer gets 403.

## How it works

The node connects to the VNC server of the den and keeps a copy of the screen. When the screen changes, it sends a frame to `ffmpeg`, at most at the frame rate and at least once a second. `ffmpeg` runs in a helper container from the Knoll Desktop image on the same runtime, with no network. Nothing runs inside the den, so this works for every runtime (also gVisor) and for custom images. The node reads the screen from the start request on. While the helper container starts (1 to 2 s), it keeps the frames with their capture time, up to 128 MiB, and then sends them first. So the video is as long as the recording ran. When the helper does not start in 10 s, the recording fails with an error.

The helper uses the newest Desktop image of the runtime of the den, not the image of the den.

## Cost

Measured on linux-box (12 CPUs, WSL2), a 1280x800 XFCE desktop at 15 fps, MP4, 60 s for each run. CPU is in percent of one core. "Node" is the Knoll node process, "encoder" is the `ffmpeg` helper container.

| Isolation | Desktop | CPU of the node | CPU of the encoder | Size per minute |
|---|---|---|---|---|
| gVisor (runsc) | Idle | 1.2 % | 31.5 % | 0.19 MB |
| gVisor (runsc) | Busy | 23.4 % | 121.8 % | 50.3 MB |
| runc | Idle | 1.2 % | 28.9 % | 0.19 MB |
| runc | Busy | 21.3 % | 101.7 % | 56.4 MB |

- **Idle:** nothing on the screen changes. The node sends a frame once a second, and the encoder repeats it.
- **Busy:** a full-screen terminal that scrolls random text without a stop. This is a worst case: almost every pixel changes in every frame. A terminal that prints a line each second gave about 1.4 MB per minute.
- Without a recording, the node uses 0.1 % CPU in both cases.

## MCP

`screenshot` (with `save_on_node_dir`), `start_recording`, `stop_recording`, `list_recordings`. See [agents and MCP](agents-mcp.md).
