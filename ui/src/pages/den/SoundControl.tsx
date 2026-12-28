import { useCallback, useEffect, useRef, useState } from 'react'
import type { Den } from '../../api/types'
import { useApp } from '../../app-context'
import { CopyField } from '../../components/CopyButton'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { SoundIcon } from '../../components/Icons'
import { Menu } from '../../components/Menu'
import { hasFeature, RELAY_FEATURE_SINCE, relayHasFeature } from '../../lib/features'
import {
  allowOutputNames,
  hasOutputPicker,
  loadSoundPrefs,
  outputDevices,
  outputWay,
  pickOutput,
  saveSoundPrefs,
  Speaker,
  type OutputDevice,
  type SoundPrefs,
  type SpeakerState,
} from '../../lib/speaker'
import { versionLabel } from '../../lib/updates'
import { usePortsEnv } from './ports/usePortsEnv'

const INSTALL = 'sudo apt-get update && sudo apt-get install -y --no-install-recommends pulseaudio'

type Shown = SpeakerState['kind'] | 'off'

const TEXT: Record<Shown, string> = {
  off: 'The sound is off.',
  connecting: 'Connecting to the sound…',
  on: 'The sound is on.',
  blocked: 'The browser blocks the sound until you click.',
  reconnecting: 'The sound connection was lost. Reconnecting…',
  'no-server': 'This den has no sound server.',
  'too-many': 'Too many people listen to this den now.',
}

/** The short text on the button. */
const LABEL: Partial<Record<Shown, string>> = {
  connecting: 'Sound…',
  blocked: 'Click to hear',
  reconnecting: 'Sound…',
  'no-server': 'No sound',
  'too-many': 'No sound',
}

/**
 * The sound of a den: on and off, the volume and the output device. It keeps its state to itself, so nothing here
 * renders the display again.
 */
export function SoundControl({ nodeId, den, narrow }: { nodeId: string; den: Den; narrow: boolean }) {
  const { client } = useApp()
  const { env, node, nodes } = usePortsEnv(nodeId, den)
  const [prefs, setPrefs] = useState(loadSoundPrefs)
  const [state, setState] = useState<SpeakerState>({ kind: 'connecting' })
  const [missing, setMissing] = useState(false)
  /** The user turned the sound on in this view: a problem then opens the menu. */
  const [asked, setAsked] = useState(false)
  const speaker = useRef<Speaker | null>(null)
  const latest = useRef(prefs)
  const wasBlocked = useRef(false)

  const oldNode = !!node && !hasFeature(node, 'audio')
  const oldRelay = env.relay && !!env.relayInfo && !relayHasFeature(env.relayInfo, 'audio')
  // Without the node list or the relay info, the connection itself tells.
  const known = nodes.error !== undefined || (!!nodes.data && (!env.relay || !!env.relayInfo || env.relayError !== undefined))
  const usable = known && !oldNode && !oldRelay
  const running = den.state === 'running'
  const active = prefs.on && usable && running
  const denId = den.id
  const url = useCallback((codec: string) => client.wsUrl(nodeId, denId, 'audio/speaker', { codec }), [client, nodeId, denId])

  useEffect(() => {
    latest.current = prefs
    saveSoundPrefs(prefs)
  }, [prefs])
  useEffect(() => {
    if (!active) return
    const s = new Speaker({ url, volume: latest.current.volume, device: latest.current.device, onState: setState, onMissing: setMissing })
    speaker.current = s
    return () => {
      speaker.current = null
      s.close()
    }
  }, [active, url])

  const change = (next: Partial<SoundPrefs>) => setPrefs((p) => ({ ...p, ...next }))
  const shown: Shown = active ? state.kind : 'off'
  const problem = shown === 'no-server' || shown === 'too-many'
  const note = () => {
    wasBlocked.current = shown === 'blocked'
  }
  const toggle = () => {
    // A press on the page already lets the browser play. This click must not turn the sound off then.
    if (wasBlocked.current || shown === 'blocked') {
      wasBlocked.current = false
      speaker.current?.resume()
      return
    }
    setAsked(!prefs.on)
    change({ on: !prefs.on })
  }
  const label = LABEL[shown] ?? 'Sound'

  return (
    <span className="toolbar-group sound-control">
      <button
        type="button"
        className={`btn small${problem ? ' warn-text' : ''}`}
        aria-pressed={prefs.on}
        aria-label={shown === 'blocked' ? label : 'Sound'}
        title={oldNode || oldRelay ? 'This needs a newer Knoll. See the sound settings.' : TEXT[shown]}
        disabled={!usable || !running}
        onPointerDown={note}
        onKeyDown={note}
        onClick={toggle}
      >
        <SoundIcon on={shown === 'on'} />
        {(!narrow || shown === 'blocked') && ` ${label}`}
      </button>
      <Menu key={problem && asked ? 'problem' : 'menu'} defaultOpen={problem && asked} label="" ariaLabel="Sound settings" className="sound-menu">
        {() => (
          <div className="sound-panel">
            {oldNode ? (
              <p className="small">
                <NeedsUpgrade node={node} feature="audio" onStarted={nodes.reload} /> The node cannot send the sound of a den.
              </p>
            ) : oldRelay ? (
              <p className="small">
                <span className="chip warn-chip">Needs Knoll {versionLabel(RELAY_FEATURE_SINCE.audio)} on the relay</span> The relay
                cannot pass the sound of a den.
              </p>
            ) : (
              <>
                <p className="small" role="status">
                  {TEXT[shown]}
                </p>
                {shown === 'no-server' && <NoServer />}
                {problem && (
                  <button type="button" className="btn small" onClick={() => speaker.current?.again()}>
                    Try again
                  </button>
                )}
              </>
            )}
            <label className="sound-row small">
              <span>Volume</span>
              <input
                type="range"
                min={0}
                max={100}
                value={Math.round(prefs.volume * 100)}
                onChange={(e) => {
                  const volume = Number(e.target.value) / 100
                  change({ volume })
                  speaker.current?.setVolume(volume)
                }}
              />
            </label>
            <Output
              device={prefs.device}
              missing={active && missing}
              onSelect={(device) => {
                change({ device })
                setMissing(false)
                speaker.current?.setDevice(device)
              }}
            />
          </div>
        )}
      </Menu>
    </span>
  )
}

function NoServer() {
  return (
    <div className="stack small">
      <p>Its image is older than the sound support. Run this command in the terminal of the den. All files stay.</p>
      <CopyField label="Command" value={INSTALL} />
      <p>Then select Try again, and start Firefox in the den again.</p>
    </div>
  )
}

interface OutputProps {
  device: OutputDevice | null
  /** The selected device is not there now. */
  missing: boolean
  onSelect: (device: OutputDevice | null) => void
}

/** The output device of this computer. */
function Output({ device, missing, onSelect }: OutputProps) {
  const [devices, setDevices] = useState<OutputDevice[]>([])
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    let gone = false
    const load = () => void outputDevices().then((d) => !gone && setDevices(d))
    load()
    navigator.mediaDevices?.addEventListener?.('devicechange', load)
    return () => {
      gone = true
      navigator.mediaDevices?.removeEventListener?.('devicechange', load)
    }
  }, [])

  if (!outputWay()) return <p className="muted small">The sound follows the output of the system: this browser cannot select a device.</p>
  if (!navigator.mediaDevices) {
    return (
      <p className="muted small">
        The sound uses the system default. This page has no HTTPS, so the browser gives no list of devices.
      </p>
    )
  }
  const picker = hasOutputPicker()
  const show = async () => {
    setError(null)
    try {
      if (picker) {
        const d = await pickOutput()
        if (d) {
          setDevices((l) => [...l.filter((x) => x.id !== d.id), d])
          onSelect(d)
        }
        return
      }
      await allowOutputNames()
      setDevices(await outputDevices())
    } catch (err) {
      const name = err instanceof Error ? err.name : ''
      setError(
        name === 'NotFoundError'
          ? 'This computer has no microphone, so the browser gives no names.'
          : 'The browser has no permission for the microphone, so it gives no names.',
      )
    }
  }
  const list = device && !devices.some((d) => d.id === device.id) ? [...devices, device] : devices
  return (
    <div className="stack small">
      <label className="sound-row">
        <span>Output</span>
        <select value={device?.id ?? ''} onChange={(e) => onSelect(list.find((d) => d.id === e.target.value) ?? null)}>
          <option value="">System default</option>
          {list.map((d) => (
            <option key={d.id} value={d.id}>
              {d.label}
            </option>
          ))}
        </select>
      </label>
      {missing && device && (
        <p className="warn-text" role="status">
          {device.label} is not connected. The sound uses the system default.
        </p>
      )}
      {(picker || devices.length === 0) && (
        <>
          <button type="button" className="btn small" onClick={() => void show()}>
            {picker ? 'Select a device…' : 'Show the devices'}
          </button>
          {!picker && (
            <p className="muted">
              The browser gives the names only with the permission for the microphone. Knoll stops the microphone at once and
              sends nothing.
            </p>
          )}
        </>
      )}
      {error && (
        <p className="warn-text" role="alert">
          {error}
        </p>
      )}
    </div>
  )
}
