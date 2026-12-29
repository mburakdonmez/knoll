# Sound

You hear the sound of a desktop den on the speaker or the headphones of your computer. When you turn on the microphone, the programs in the den hear you. Both also work for a den on another node, through a relay. The microphone is off until you turn it on.

## Turn the sound on

1. Open the den, and select the **Display** tab.
2. Select **Sound** in the toolbar. In a narrow window, the button shows only its icon.
3. Play something in the den, for example a video in Firefox.

The arrow next to **Sound** opens the volume and the output device. The pop-out window has the same button. Knoll remembers the button, the volume and the device on this computer, for each address where you open the UI. At the first visit, the sound is off.

- The sound goes on when you select another tab of the den, or when the window is in the background. It also goes on when you close the window of the desktop app on macOS and Windows, because the app stays in the tray. It ends when you leave the page of the den.
- **Click to hear:** the browser starts no sound before you click or press a key on the page.
- **Reconnecting:** the connection ended. Knoll connects again by itself. A problem with the sound does not stop the display.
- **The den gives no answer:** the node is there, but the start of the sound in the den got no answer. Knoll tries again after 1 to 5 minutes, or when you select **Try again**.
- At most 8 connections can listen to one den at a time.

## Who can hear a den

Everybody with the permission `view` on the den, as for its live screen. The [activity log](activity.md) of the den shows who listened and when. One person who listens changes nothing for the others, and the volume is only for your computer.

An older relay does not know the sound: the menu then shows **Needs Knoll v0.3.4 on the relay**. For an older node, it shows **Needs Knoll v0.3.4** with **Upgrade**.

## Select the output device

The list always starts with **System default**. Browsers show the names of the devices only on a page with HTTPS or on `localhost`. Most browsers also want the permission for the microphone first. **Show the devices** asks for it. Knoll then stops the microphone at once and sends nothing.

| Where you open Knoll | Output devices |
|---|---|
| Chrome, Edge (110 or later), the app on Windows | A list, after **Show the devices** |
| Firefox (116 or later) | **Select a device…** opens the list of Firefox. It needs no microphone permission. |
| Safari (18.4 or later), the app on macOS (15.4 or later) | A list, after **Show the devices**. It needs a computer with a microphone. |
| The app on Linux, older browsers | The sound follows the output of the system |
| A relay with plain HTTP | The sound works and uses the system default. There is no list. |

If the device goes away, the sound uses the system default and the menu says so. When the device comes back, Knoll uses it again.

**After you load the page again, start the app again or open the pop-out window**, Knoll remembers your device, but some browsers want a click before they use it. Until then, the sound uses the system default:

| Where you open Knoll | What you do |
|---|---|
| Chrome, Edge, the app on Windows | Nothing, when the browser keeps the permission for the microphone. After a permission for one visit, select **Use** with the name of the device. |
| Firefox | Click one time anywhere on the page. If the device is not connected, Firefox opens its list then, one time for each page load. |
| Safari, the app on macOS | Select **Use** with the name of the device, next to **Sound**. Some versions need one more click on the page. |

**Use** opens the microphone for a moment when the browser wants that. Knoll sends nothing from it. Knoll never opens the microphone without a click on **Use**, **Show the devices** or **Turn on the microphone**.

**Bluetooth:** many headsets have a low sound quality while a program uses their microphone. This can occur for a moment when you select **Show the devices**. While the microphone is on, Chrome and Edge keep the output device open. So a headset for two devices can stay with this computer. For good sound while you speak, use the headset as the output and the microphone of your computer as the input. On Linux, some systems add the microphone of the headset when a recording starts. If Knoll turns the microphone off because of that, first select the profile for calls of the headset in the sound settings.

## Turn the microphone on

**While the microphone is on, every person who may use this den and every program in it can record it.** Knoll sends it only to this den. The people who listen to the den do not hear it, unless a program in the den plays it, for example a microphone test. Then everybody with `view` can hear it.

1. Open the den, and select the **Display** tab.
2. Select the button with the microphone, next to **Sound**.
3. Select the input device. **Show the devices** asks the browser for the names. In Chrome, Edge and the app on Linux, **System default** does not start, because they do not say which microphone it is. Select a microphone in the list there. If you allow another microphone than the default in the question of Firefox, Firefox asks again for the default.
4. Select **Turn on the microphone**. The browser and the system can ask for the permission.
5. In the den, use a program that records, for example a call in Firefox. Its microphone has the name "Microphone".

A sign at the bottom of the window shows **Microphone on**, the den, the device and the level of the sound that the den gets. Wait for it before you speak. The start can take some seconds, because the sound devices of the den and of your computer wake first. **Turn off** stops the microphone. The sign also shows in the other tabs of the den and in the pop-out window.

The microphone starts only with your click, for one den and one window. It never starts or connects again by itself. Knoll remembers only the device. The microphone goes off, and the browser frees the device, when:

- you select **Turn off**, turn on **View only**, or close the page of the den
- you close the window. This includes a window of the desktop app that goes to the tray, and **Hide Knoll** on macOS. A minimized window does not stop the microphone.
- you move the display to the pop-out window or back
- the den stops or restarts, or the connection ends
- the device goes away, or the system changes its default device while you use **System default**
- on Linux, you connect another microphone, or your microphone was the default of the system and the browser tells another default. The system can then change your microphone too.
- the browser does not say in time which microphones are connected
- your computer sleeps, or its clock changes by some seconds, forward or back
- you lose the permission `use` or the access to the den, or your session ends. Knoll looks at this every few seconds while the microphone is on.

The sign then says why, if you did not do it yourself. After the end of your session, the sign-in page says it.

Knoll never selects another microphone by itself, and it stops when it sees that the system did. On Linux, it cannot see each change: read [The system changes the microphone](#the-system-changes-the-microphone).

- **The browser forgot the device**, for example after you deleted the data of the site: Knoll starts nothing, also when a microphone with the same name is connected. Select the microphone again.
- **Two equal microphones in Firefox:** Firefox does not tell them apart, and it can open the wrong one. So Knoll starts nothing. Disconnect one of them, or use another browser.
- **Only one of two equal microphones is connected in Firefox:** Firefox uses that one, also when you selected the other one.

You need the permission `use` on the den, as for the keyboard and the mouse. At most 4 microphones can be on in one den at a time. The [activity log](activity.md) of the den shows who used a microphone and when. The microphone needs Knoll v0.3.4 on the node and on the relay.

| Message | What you do |
|---|---|
| No permission | Allow the microphone for the page in the browser. On macOS, also look in **System Settings → Privacy & Security → Microphone**. On Windows, look in **Settings → Privacy & security → Microphone**. |
| This page has no HTTPS | Browsers give a microphone only to a page with HTTPS or on `localhost`. Open the relay with HTTPS, or use the desktop app. |
| The device is not connected | Connect it, or select another one. Knoll never selects another microphone by itself. |
| The device did not open | Close the program that uses it. |
| Knoll cannot reach the sound of this den, or another program uses the TCP port 14713 | See [A den from an older image](#a-den-from-an-older-image). |
| This den has no sound server | See [A den from an older image](#a-den-from-an-older-image). Then turn the microphone on again. |

The browser removes echo and noise, and sets the level. So music through the microphone sounds worse than a voice.

### The system changes the microphone

**On Linux, turn the microphone off before you connect or unplug a headset, or change the sound settings.** PulseAudio and PipeWire can move the sound of a browser to another microphone, and the browser does not always tell it. They do this when your microphone goes away, and when it is the default of the system and the default changes. So a microphone that is not the system default is the safest one.

| On Linux | Chrome, Edge | Firefox | The app |
|---|---|---|---|
| You disconnect a USB or Bluetooth microphone | Goes off | Goes off | Goes off |
| You connect another microphone | Goes off | Goes off, but see below | Goes off, but the den can hear a headset in the audio jack |
| You change the default of the system, and your microphone was the default | **The den can hear the new microphone** | Goes off, but see below | **The den can hear the new microphone** |
| You move the browser to another microphone in the sound settings | **The den hears it** | **The den hears it** | **The den hears it** |
| You unplug a headset from the audio jack, and it is one device with the internal microphone | **The den hears the internal microphone** | **The den hears the internal microphone** | **The den hears the internal microphone** |

- "Goes off" means that the den hears no other microphone. For this, the page keeps the sound for some time: about 150 ms in Chrome, Edge and the app, and 300 ms in Firefox.
- **Firefox tells a new or another default microphone only while its window has the focus.** If you work in another window, for example in the sound settings, the microphone goes off when you come back to Firefox. Until then, the den can hear the new microphone on a computer with PipeWire. If your microphone became the default and lost this again before you came back, Knoll does not see it, and the microphone stays on.
- In the other cases, the microphone stays on and the sign keeps the old name.
- When a microphone loses its contact for less than about 100 ms, Knoll can miss this. The den can then hear another microphone.
- The app can keep a recording of your microphone open after a change of the default. Nothing of it goes to a den. If the system still shows a recording after **Turn off**, quit the app.

On macOS and Windows, the microphone goes off when you disconnect a USB or Bluetooth microphone, or a headset in an audio jack that is a device of its own. The den hears no other one. For this, the page keeps the sound for some time on macOS: 300 ms in Firefox, and 50 ms in Chrome and Edge.

**On all systems, turn the microphone off before you unplug a headset.** On some computers, the headset in the audio jack and the internal microphone are one device. Then the den hears the internal microphone after the unplug, and no browser tells it. Only Chrome and Edge on macOS show another name for the device, and the microphone goes off.

## A den from an older image

A den keeps the image from its creation. A den from an image before v0.3.4 has no sound server, and the menu of the sound tells you so. You do not have to make the den again:

1. Run this command in the terminal of the den:

   ```sh
   sudo apt-get update && sudo apt-get install -y --no-install-recommends pulseaudio
   ```

2. Select **Try again** in the menu of the sound.
3. Close Firefox in the den and start it again. A program that started before the sound server has no sound.

All files stay. The package stays after a stop and a start of the den. In such a den, Firefox can have short dropouts while the den uses all its CPU time. To prevent this, start Firefox from the terminal with `PULSE_LATENCY_MSEC=150 firefox`. New dens have this setting.

**Knoll cannot reach the sound of this den:** the container of such a den has no port for the sound. With Docker on Linux or in WSL, OrbStack and the built-in runtime on Linux, Knoll reaches it without the port. With Docker Desktop and with the built-in runtime on macOS and Windows, make a clone. The clone has the port and all files:

1. Select **Clone…** on the page of the den, or run `knoll den clone <den>`.
2. Open the clone and select **Sound**, or turn the microphone on.
3. If the menu says that the clone has no sound server, run the command above in the clone.

**Another program in the den uses the TCP port 14713:** Knoll needs this port in the den for the sound. Stop the program, then select **Try again**, or turn the microphone on again.

A den from a custom image needs `pulseaudio`, `python3` and `libopus0`. Without `libopus0`, the sound needs more bandwidth. The sound server uses the folder `/run/user/<uid>`, or `XDG_RUNTIME_DIR` of the image. Set `XDG_RUNTIME_DIR` to that folder for the programs of the den, so that they find the sound server.

## Bandwidth and delay

| | Bandwidth | When |
|---|---|---|
| Opus, 48 kHz stereo | About 100 kbit/s | The usual case |
| PCM, 24 kHz stereo | About 770 kbit/s | A relay with plain HTTP, or a browser without WebCodecs (before Chrome 94, Firefox 130 or Safari 26) |
| Microphone, Opus mono | About 45 kbit/s | The usual case |
| Microphone, PCM mono | About 390 kbit/s | A browser without WebCodecs, or a den without `libopus0` |

While the den is silent, it sends only one small message each second. The microphone also sends silence.

The browser keeps 60 to 200 ms of sound before it plays it, and up to 300 ms for a moment. The programs in the den add about 150 ms. Knoll drops old sound, so the delay does not grow:

- **On a slow line, a busy display cuts the sound.** The display, the sound and the microphone of a remote den use the same connection. The numbers are from a line with a round trip of 40 ms. With a terminal that filled the whole screen with random text all the time, 8 Mbit/s lost about 15 % of the microphone, and 2 Mbit/s lost more than half of the microphone and of the sound. With a quiet display, some lines of text or a small video, 2 Mbit/s lost nothing.
- **On a line with a round trip of more than about 0.5 s**, for example a satellite line, the sound has gaps all the time.

When the clock of the den is a little too fast or too slow, the browser plays the sound up to 2 % slower or faster. So the sound has no gaps, and the change of the pitch is small.

While somebody listens, the den uses about 20 % of one CPU with gVisor (about 4 % with `runc`) and about 45 MB of memory. When nobody listens, the sound server sleeps.

The den keeps 180 ms of the microphone, and up to 300 ms after holes. On Linux, the page also keeps the sound for some time, see [The system changes the microphone](#the-system-changes-the-microphone). In a test on Linux with 4 CPUs, the delay from the microphone to the den was about 400 ms in Chrome and 550 to 730 ms in Firefox. The browsers used at most 24 % and 14 % of one CPU. The line adds its own delay. Programs with the `PULSE_LATENCY_MSEC=150` of new dens add up to 150 ms. As for the sound, the den drops old sound and follows the clock of your computer. Each microphone uses about 10 % of one CPU with gVisor and about 30 MB of memory in the den. In a den that uses all its CPU time, the microphone has many holes. Then stop other programs in the den, or give the den more CPUs.

## What it does not do

- Screen [recordings](recording.md) have no sound.
- The CLI and the MCP tools have no command for the sound or the microphone.
- Shell dens have no sound.

The protocol is in [Architecture](ARCHITECTURE.md#sound).
