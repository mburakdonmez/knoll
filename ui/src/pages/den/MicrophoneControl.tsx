import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import type { Den } from '../../api/types'
import { useApp } from '../../app-context'
import { MicrophoneIcon } from '../../components/Icons'
import { Menu } from '../../components/Menu'
import { notAllowed } from '../../lib/allowed'
import {
  loadMicrophone,
  Microphone,
  microphones,
  noMicrophone,
  saveMicrophone,
  type MicrophoneEnd,
  type MicrophoneState,
} from '../../lib/microphone'
import { readShell } from '../../lib/shell'
import { allowOutputNames, findOutput, type OutputDevice as Device } from '../../lib/speaker'
import { OldPeer } from './OldPeer'
import { NoServer } from './SoundControl'
import { useSoundPeers } from './useSoundPeers'

const WHO_HEARS = 'While the microphone is on, every person who may use this den and every program in it can record it.'

/** Where the system permits the microphone. */
function systemSettings(): string {
  const { userAgent } = navigator
  if (userAgent.includes('Macintosh')) return ' On macOS, also look in System Settings → Privacy & Security → Microphone.'
  if (userAgent.includes('Windows')) return ' On Windows, also look in Settings → Privacy & security → Microphone.'
  return ''
}

/** Why the microphone is off. device is the selected one, or the system default. */
function endText(why: MicrophoneEnd, device: string): string {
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
    case 'other':
      return `The browser opened another microphone than ${device}, so Knoll stopped it. Select the microphone again.`
    case 'unknown-default':
      return 'This browser does not say which microphone is the system default. Select a microphone in the list.'
    case 'unplugged':
      return `${device} is not available any more.`
    case 'default-changed':
      return 'The system has another default microphone now. Turn the microphone on again to use it.'
    case 'asleep':
      return 'The browser gave no sound for some seconds, for example because the computer slept.'
    case 'failed':
      return 'The browser could not record the microphone. Try again.'
    case 'no-server':
      return 'This den has no sound server.'
    case 'too-many':
      return 'Too many microphones are on in this den now.'
    case 'den-stopped':
      return 'The den stopped.'
    case 'sound-ended':
      return 'The sound server of the den ended. Turn the microphone on again.'
    case 'lost':
      return 'The connection to the den ended.'
  }
}

interface MicrophoneControlProps {
  nodeId: string
  den: Den
  /** The display takes no input. */
  viewOnly: boolean
  /** The user has the action use on the den. */
  mayUse: boolean
}

/**
 * The microphone of the user for a den. It is off until a click on the button in its menu, and off again after each end:
 * nothing else makes a Microphone. Mount it with a key for the den.
 */
export function MicrophoneControl({ nodeId, den, viewOnly, mayUse }: MicrophoneControlProps) {
  const { client } = useApp()
  const peers = useSoundPeers(nodeId, den, 'microphone')
  const [device, setDevice] = useState(loadMicrophone)
  const [state, setState] = useState<MicrophoneState>({ kind: 'off' })
  const microphone = useRef<Microphone | null>(null)
  const level = useRef<HTMLSpanElement>(null)

  const running = den.state === 'running'
  const usable = peers.usable && running && mayUse && !viewOnly

  useEffect(() => {
    if (!usable) microphone.current?.close(running ? undefined : 'den-stopped')
  }, [usable, running])
  // The page of the den closes, the den changes, or the display moves to or from its own window.
  useEffect(() => () => microphone.current?.close(), [])

  const select = (d: Device | null) => {
    saveMicrophone(d)
    setDevice(d)
  }
  const turnOn = () => {
    microphone.current?.close()
    microphone.current = new Microphone({
      url: (codec) => client.wsUrl(nodeId, den.id, 'audio/microphone', { codec }),
      device,
      onState: setState,
      onLevel: (peak) => {
        // From -60 dB to the loudest sound.
        if (level.current) level.current.style.transform = `scaleX(${Math.max(0, 1 + Math.log10(peak + 1e-9) / 3)})`
      },
      onDevice: select,
    })
  }
  const turnOff = () => microphone.current?.close()
  const deviceName = device?.label ?? 'The default microphone'

  if (!mayUse) {
    return (
      <button type="button" className="btn small" aria-label="Microphone" disabled title={notAllowed('use', 'den')}>
        <MicrophoneIcon on={false} />
      </button>
    )
  }
  return (
    <span className="toolbar-group sound-control">
      {state.kind === 'off' ? (
        <Menu
          label={
            <span title="Microphone">
              <MicrophoneIcon on={false} />
            </span>
          }
          ariaLabel="Microphone"
          className="sound-menu"
        >
          {() => (
            <div className="sound-panel small">
              {peers.old ? (
                <OldPeer peers={peers} feature="microphone" what="a microphone" />
              ) : (
                <Off
                  device={device}
                  onSelect={select}
                  onTurnOn={turnOn}
                  blocked={
                    !running
                      ? 'The den does not run.'
                      : viewOnly
                        ? 'View only is on. Turn it off to use the microphone.'
                        : null
                  }
                  usable={usable}
                />
              )}
            </div>
          )}
        </Menu>
      ) : (
        <button type="button" className="btn small mic-on" aria-label="Turn off the microphone" title="Turn off the microphone" onClick={turnOff}>
          <MicrophoneIcon on />
        </button>
      )}
      {(state.kind !== 'off' || state.why) &&
        createPortal(
          state.kind !== 'off' ? (
            <div className={`mic-sign${state.kind === 'on' ? ' live' : ''}`} role="status">
              <span className="mic-dot" aria-hidden="true" />
              <span className="mic-text">
                {state.kind === 'on' ? (
                  <>
                    <strong>Microphone on</strong> in {den.name} · {state.label}
                  </>
                ) : state.kind === 'asking' ? (
                  'The microphone waits for your permission.'
                ) : (
                  'The microphone starts…'
                )}
              </span>
              {state.kind === 'on' && (
                <span className="mic-level" aria-hidden="true" title="The sound that the den gets">
                  <span ref={level} />
                </span>
              )}
              <button type="button" className="btn small" onClick={turnOff}>
                Turn off
              </button>
            </div>
          ) : (
            <div className="mic-sign" role="alert">
              <div className="mic-text">
                <strong>Microphone off.</strong> {endText(state.why!, deviceName)}
                {state.why === 'no-server' && <NoServer again="Turn on the microphone" />}
              </div>
              <button type="button" className="btn small" onClick={() => setState({ kind: 'off' })}>
                Close
              </button>
            </div>
          ),
          document.body,
        )}
    </span>
  )
}

interface OffProps {
  device: Device | null
  onSelect: (device: Device | null) => void
  onTurnOn: () => void
  /** Why the microphone cannot start now; null when it can. */
  blocked: string | null
  usable: boolean
}

/** The menu while the microphone is off. */
function Off({ device, onSelect, onTurnOn, blocked, usable }: OffProps) {
  const [devices, setDevices] = useState<Device[]>([])
  const [error, setError] = useState<MicrophoneEnd | null>(noMicrophone)

  useEffect(() => {
    let gone = false
    const load = () => void microphones().then((d) => !gone && setDevices(d))
    load()
    navigator.mediaDevices?.addEventListener?.('devicechange', load)
    return () => {
      gone = true
      navigator.mediaDevices?.removeEventListener?.('devicechange', load)
    }
  }, [])

  const show = async () => {
    setError(null)
    try {
      await allowOutputNames()
      setDevices(await microphones())
    } catch (err) {
      setError(err instanceof DOMException && err.name === 'NotFoundError' ? 'none' : 'denied')
    }
  }
  const selected = device && (findOutput(devices, device) ?? device)
  const list = selected && !devices.includes(selected) ? [...devices, selected] : devices
  const never = error === 'insecure' || error === 'unsupported'
  return (
    <>
      <p>The microphone is off.</p>
      {error && (
        <p className="warn-text" role="alert">
          {endText(error, '')}
        </p>
      )}
      {!never && (
        <>
          <label className="sound-row">
            <span>Input</span>
            <select value={selected?.id ?? ''} onChange={(e) => onSelect(list.find((d) => d.id === e.target.value) ?? null)}>
              <option value="">System default</option>
              {list.map((d) => (
                <option key={d.id} value={d.id}>
                  {d.label}
                </option>
              ))}
            </select>
          </label>
          {devices.length === 0 && (
            <>
              <button type="button" className="btn small" onClick={() => void show()}>
                Show the devices
              </button>
              <p className="muted">
                The browser gives the names only with the permission for the microphone. Knoll stops the microphone at once and
                sends nothing.
              </p>
            </>
          )}
          <p>{WHO_HEARS}</p>
          {blocked && <p className="warn-text">{blocked}</p>}
          <button type="button" className="btn small primary" disabled={!usable} onClick={onTurnOn}>
            Turn on the microphone
          </button>
        </>
      )}
    </>
  )
}
