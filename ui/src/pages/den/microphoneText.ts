import type { MicrophoneEnd } from '../../lib/microphone'
import { readShell } from '../../lib/shell'

/** Where the system permits the microphone. */
function systemSettings(): string {
  const { userAgent } = navigator
  if (userAgent.includes('Macintosh')) return ' On macOS, also look in System Settings → Privacy & Security → Microphone.'
  if (userAgent.includes('Windows')) return ' On Windows, also look in Settings → Privacy & security → Microphone.'
  return ''
}

/** Why the microphone is off. device names the one that ended or did not open. */
export function endText(why: MicrophoneEnd, device: string): string {
  const app = readShell() !== null ? 'Knoll' : 'The browser'
  switch (why) {
    case 'insecure':
      return 'This page has no HTTPS, so the browser gives no microphone. Open the relay with HTTPS, or use the desktop app.'
    case 'unsupported':
      return `${app} cannot use a microphone here. Open Knoll in a newer browser.`
    case 'denied':
      return `${app} has no permission for the microphone. Allow it, and turn the microphone on again.${systemSettings()}`
    case 'none':
      return `${app} finds no microphone. Connect one.${systemSettings()}`
    case 'busy':
      return `${device} did not open. Another program can be using it.`
    case 'gone':
      return `${device} is not connected. Connect it, or select another microphone.`
    case 'unclear':
      return `${device}: Knoll cannot tell which microphone this is. Select the microphone again. If two microphones have the same name, disconnect one of them.`
    case 'other':
      return `The browser opened another microphone than ${device}, so Knoll stopped it. Select the microphone again.`
    case 'unknown-default':
      return 'This browser does not say which microphone is the system default. Select a microphone in the list.'
    case 'unplugged':
      return `${device} is not available any more.`
    case 'default-changed':
      return 'The system changed its default microphone, and it can change yours too. Turn the microphone on again.'
    case 'new-device':
      return 'A new microphone appeared, and the system can switch to it by itself. Turn the microphone on again. With a Bluetooth headset, first select its profile for calls in the sound settings of the system.'
    case 'slow':
      return `${app} did not say in time which microphones are connected. Turn the microphone on again. In Firefox, stay in this window until it is on.`
    case 'window-closed':
      return 'You closed or hid the window.'
    case 'no-use':
      return 'You do not have the permission "use" on this den any more.'
    case 'no-access':
      return 'The den is gone, or you have no access to it any more.'
    case 'asleep':
      return 'The browser gave no sound for some seconds, for example because the computer slept or its clock changed.'
    case 'failed':
      return 'The browser could not record the microphone. Try again.'
    case 'wrong-message':
      return 'The node sent a message that Knoll does not know, so the microphone stopped. Turn it on again.'
    case 'no-server':
      return 'This den has no sound server.'
    case 'too-many':
      return 'Too many microphones are on in this den now.'
    case 'no-port':
      return 'Knoll cannot reach the sound of this den.'
    case 'port-busy':
      return 'Another program in the den uses the TCP port 14713. Knoll needs it for the sound. Stop that program, then turn the microphone on again.'
    case 'den-stopped':
      return 'The den stopped.'
    case 'sound-ended':
      return 'The sound server of the den ended. Turn the microphone on again.'
    case 'lost':
      return 'The connection to the den ended.'
  }
}
