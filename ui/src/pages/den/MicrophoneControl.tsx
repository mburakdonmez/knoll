import { useEffect, useState } from 'react'
import type { Den } from '../../api/types'
import { MicrophoneIcon } from '../../components/Icons'
import { Menu } from '../../components/Menu'
import { notAllowed } from '../../lib/allowed'
import { microphones, noMicrophone, reason, systemMovesMicrophone, type MicrophoneEnd } from '../../lib/microphone'
import { allowOutputNames, type OutputDevice as Device } from '../../lib/speaker'
import { useMicrophone } from './microphoneContext'
import { endText } from './microphoneText'
import { OldPeer } from './OldPeer'
import { useSoundPeers } from './useSoundPeers'

const WHO_HEARS =
  'While the microphone is on, every person who may use this den and every program in it can record it. If a program in the den plays it, the listeners hear it too.'
// No browser tells each change: the user selects another default, or a headset and the internal microphone are one device.
const UNPLUG = 'Turn the microphone off before you unplug a headset.'
const MOVES =
  'On Linux, the system can change to another microphone, and the browser does not always tell Knoll. Turn the microphone off before you connect or unplug a headset, or change the sound settings.'

interface MicrophoneControlProps {
  nodeId: string
  den: Den
  /** The display takes no input. */
  viewOnly: boolean
  /** The user has the action use on the den. */
  mayUse: boolean
}

/** The button of the microphone in the toolbar. Its menu has the only button that turns the microphone on. */
export function MicrophoneControl({ nodeId, den, viewOnly, mayUse }: MicrophoneControlProps) {
  const peers = useSoundPeers(nodeId, den, 'microphone')
  const { state, device, select, turnOn, turnOff } = useMicrophone()
  const running = den.state === 'running'

  useEffect(() => {
    if (viewOnly && mayUse) turnOff()
  }, [viewOnly, mayUse, turnOff])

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
                  usable={peers.usable && running && !viewOnly}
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
      setError(reason(err))
    }
  }
  const selected = device && (devices.find((d) => d.id === device.id) ?? device)
  const list = selected && !devices.includes(selected) ? [...devices, selected] : devices
  const never = error === 'insecure' || error === 'unsupported'
  return (
    <>
      <p>The microphone is off.</p>
      {error && (
        <p className="warn-text" role="alert">
          {endText(error, 'The microphone')}
        </p>
      )}
      {!never && (
        <>
          <label className="sound-row">
            <span>Input</span>
            <select value={selected?.id ?? ''} onChange={(e) => onSelect(list.find((d) => d.id === e.target.value) ?? null)}>
              <option value="">System default</option>
              {/* In Firefox, two devices can have the same id. */}
              {list.map((d, i) => (
                <option key={i} value={d.id}>
                  {d.label}
                  {d === device && devices.length > 0 && ' (not connected)'}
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
          <p className="warn-text">{systemMovesMicrophone() ? MOVES : UNPLUG}</p>
          {blocked && <p className="warn-text">{blocked}</p>}
          <button type="button" className="btn small primary" disabled={!usable} onClick={onTurnOn}>
            Turn on the microphone
          </button>
        </>
      )}
    </>
  )
}
