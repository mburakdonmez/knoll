---
name: knoll-desktop
description: Drive the graphical desktop of a Knoll desktop den. Take screenshots, click, type, press keys, drag and scroll with the Knoll MCP tools in a screenshot, act, check loop, and record the screen to a video file on the node or on the user's machine. Use it to test a GUI or a web app in a real browser, or to show the user what happened.
---

# Knoll desktop dens

A desktop den has an XFCE desktop. Only dens of kind `desktop` have a display. Create one with:

```sh
knoll den create --kind desktop --name desk --json
knoll den create --kind desktop --name desk --display 1920x1080 --json
```

MCP: `create_den` with `kind: "desktop"` (and `display_width`, `display_height`).

The display is 1280x800 by default. It can be from 640x480 to 7680x4320. A smaller display gives smaller screenshots and faster work.

## The loop: look, act, check

Use the MCP tools. Without them, use `knoll den input` (see below).

1. Call `screenshot`. The result is a PNG and its size in pixels.
2. Find the target in the image. Coordinates are pixels in that image, with (0,0) at the top-left corner.
3. Do one action:
   - `click` (`x`, `y`, `button`, `motion`), `double_click`, `move_mouse`
   - `drag` (`from_x`, `from_y`, `to_x`, `to_y`, `motion`)
   - `type_text` (`text`, `typing`): click the field first
   - `press_keys` (`keys`, `typing`): xdotool names, for example `Return`, `Tab`, `ctrl+l`, `ctrl+a Delete`
   - `scroll` (`x`, `y`, `direction`, `amount`)
4. If the screen must load, call `wait` (`seconds`, at most 300).
5. Call `screenshot` again. Make sure that the action did what you expected before the next step.

Rules:

- Do one action, then check. Do not chain many clicks without a screenshot.
- A coordinate outside the display fails with `bad_request`. Take a new screenshot and use its size.
- For work that needs no display (install packages, start a server, read files), use `exec`. It is faster and more reliable than the GUI.
- To open a URL, run the browser from `exec`, for example `script: "nohup firefox https://example.com >/dev/null 2>&1 &"`. Then take a screenshot.

## Typing speed

`typing` sets the wait between keys. Leave it out for the default, `immediate`.

| `mode` | Values | Use it for |
|---|---|---|
| `immediate` | 12 ms per key | Terminals, editors and long text |
| `fixed` | `delay_ms`, default 60 | An app that drops fast keys |
| `human` | `min_ms` 40, `max_ms` 160, `pause_ms` 250 (a pause after a blank or punctuation). A rare symbol such as `&` or `^` gets a longer wait before it (`type_text` only). | A site that watches the typing rhythm |

The estimated time of one call can be at most 5 minutes. The call itself can take longer. For a long text, use `immediate` (up to 10,000 characters), or split the text. A very short wait does not always help, because each key also takes time.

Characters outside ASCII (`ü`, `€`, `中`) need `python3` in the den. For a text with more than 10 different ones, for example a Chinese text, use the clipboard when you can: an app that is busy for more than about 0.25 s can get a wrong character without an error. If you type such a text, compare the result with a screenshot.

## Mouse motion

`motion` sets how the pointer goes from where it is to the target of `click`, `double_click`, `move_mouse` and `drag`. Leave it out for the default, `instant`. The click is always exactly on (x, y).

| `mode` | Default `duration_ms` | Use it for |
|---|---|---|
| `instant` | none: one jump | Speed. Most apps. |
| `linear` | 300 | A steady move, for example to show a hover effect on the way |
| `linear-ease` | 400 | The same, but it speeds up and slows down |
| `human` | 600, the mean of a 400 px move. Each move takes 0.6 to 1.4 times it. | A site that watches the pointer |

`human` also takes `curvature` (0-1, default 0.3), `jitter_px` (0-10, default 1.5), `speed_variance` (0-1, default 0.3) and `precision` (0-1, default 0.8; 1 never overshoots). Each move varies them at random.

```json
{"den": "desk", "x": 640, "y": 400, "motion": {"mode": "human"}}
```

## Input from the CLI

```sh
knoll den input desk click 640 400
knoll den input desk click 640 400 --motion human
knoll den input desk type "hello world" --typing human
knoll den input desk keys "ctrl+a Delete" --typing fixed --delay-ms 120
knoll den input desk scroll 640 400 down --steps 5
```

Also `move x y`, `drag x1 y1 x2 y2`, `click --double`, `type --file notes.txt`, and `--min-ms`, `--max-ms`, `--pause-ms` for `human`. Motion flags for `click`, `move` and `drag`: `--motion`, `--duration 500ms`, `--rate`, and `--curvature`, `--jitter`, `--speed-variance`, `--precision` for `human`.

## Screenshots from the CLI

```sh
knoll den screenshot desk -o desk.png
knoll den screenshot desk -o -
knoll den screenshot desk --remote /data/shots
```

`--remote` saves the PNG on the node, in an allowed folder. MCP: `screenshot` with `save_on_node_dir`.

## Record the screen

Recordings have no audio. Recording needs `use` on the den.

MCP:

1. Call `start_recording` with `den`. Keep the `id` of the result.
2. Do the work.
3. Call `stop_recording` with `den` and `recording` (the id). The result has `path`, `bytes` and `duration_sec`.

`where`:

- `node` (default): the node writes the file on its host, in the recordings folder of the den or in `dir`. It goes on after your session ends. Always stop it, or set `max_duration_sec`.
- `local`: the local Knoll writes the file on the user's machine, at `path`. It needs the Knoll app or `knoll serve` on that machine.

CLI:

```sh
knoll den record desk --max-duration 10m --json
knoll den record ls desk --json
knoll den record stop desk rec_0123456789ab
knoll den record download desk rec_0123456789ab -o demo.mp4
knoll den record desk --local ~/Movies/ --format webm --fps 10 --scale 0.5
```

## Folders on the node

A node writes screenshots and recordings only into its allowed folders. A wrong `dir`, `--remote` or `save_on_node_dir` fails with `forbidden`, and the message lists the allowed folders. Use one of them, or leave the folder out. To see them:

```sh
knoll node folders ls build-box --json
```

Only an owner or a manager of the node can add a folder.

## When something fails

| Error | Do this |
|---|---|
| The den is a `shell` den | Create a `desktop` den. A shell den has no display. |
| `forbidden` on a folder | Use a folder from the list in the message, or no folder. |
| `forbidden` | You need `use` on the den. Ask a manager of the team. |
| `needs_upgrade` | The node runs an older Knoll. Recording, `fixed` and `human` typing need v0.2.4 or newer. A `motion` other than `instant` needs v0.2.15. Tell the user the upgrade command in the message. |
| `bad_request` "split the text" | The estimated typing time is over 5 minutes. Split the text or the key sequence. `immediate` accepts every text of up to 10,000 characters. |
| The screenshot is black or stays the same | Call `wait` for 2 to 5 seconds, then take a new screenshot. |
