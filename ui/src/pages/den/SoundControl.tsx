import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import type { Den } from '../../api/types'
import { useApp } from '../../app-context'
import { CopyField } from '../../components/CopyButton'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { SoundIcon } from '../../components/Icons'
import { Menu } from '../../components/Menu'
import { hasFeature, RELAY_FEATURE_SINCE, relayHasFeature } from '../../lib/features'
import {
  allowOutputNames,
  canSelectOutput,
  findOutput,
  hasOutputPicker,
  loadSoundPrefs,
  outputDevices,
  pickOutput,
  saveSoundPrefs,
  Speaker,
  type OutputDevice,
  type OutputState,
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
  'no-answer': 'The den gives no answer. Knoll tries again after some minutes.',
  'no-server': 'This den has no sound server.',
  'too-many': 'Too many people listen to this den now.',
  'no-port': 'Knoll cannot reach the sound of this den.',
  'port-busy': 'Another program in the den uses the TCP port 14713. Knoll needs it for the sound.',
}

/** The states that wait for the user. */
const PROBLEMS: Shown[] = ['no-server', 'too-many', 'no-answer', 'no-port', 'port-busy']

/** The short text on the button. */
const LABEL: Partial<Record<Shown, string>> = {
  connecting: 'Sound…',
  blocked: 'Click to hear',
  reconnecting: 'Sound…',
  'no-answer': 'No sound',
  'no-server': 'No sound',
  'too-many': 'No sound',
  'no-port': 'No sound',
  'port-busy': 'No sound',
}

/** The reason after a refused question for the microphone. */
function noNames(err: unknown): string {
  return err instanceof DOMException && err.name === 'NotFoundError'
    ? 'This computer has no microphone, so the browser gives no names.'
    : 'The browser has no permission for the microphone, so it gives no names.'
}

/** Why the sound does not use the selected device; null when it does. */
function outputText(output: OutputState, label: string): string | null {
  switch (output) {
    case 'ok':
      return null
    case 'gone':
      return `${label} is not connected. The sound uses the system default.`
    case 'hidden':
      return `The sound uses the system default now. The browser uses ${label} only after a click and with the permission for the microphone. Knoll opens the microphone for a moment and sends nothing.`
    case 'click':
      return `The sound uses the system default now. The browser uses ${label} only after a click.`
    case 'failed':
      return `The sound uses the system default now, because ${label} did not open.`
  }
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
  const [output, setOutput] = useState<OutputState>('ok')
  const [outputError, setOutputError] = useState<string | null>(null)
  /** The user turned the sound on in this view: the first problem after it opens the menu. */
  const [asked, setAsked] = useState(false)
  /** How many times a problem opened the menu. */
  const [opens, setOpens] = useState(0)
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

  const change = useCallback((next: Partial<SoundPrefs>) => {
    saveSoundPrefs(next)
    setPrefs((p) => ({ ...p, ...next }))
  }, [])
  useEffect(() => {
    latest.current = prefs
  }, [prefs])
  useEffect(() => {
    if (!active) return
    const { volume, device } = latest.current
    const s = new Speaker({ url, volume, device, onState: setState, onOutput: setOutput, onDevice: (d) => change({ device: d }) })
    speaker.current = s
    return () => {
      speaker.current = null
      s.close()
      setState({ kind: 'connecting' }) // an old problem must not open the menu at the next start
      setOutput('ok')
    }
  }, [active, url, change])

  const shown: Shown = active ? state.kind : 'off'
  const problem = PROBLEMS.includes(shown)
  if (problem && asked) {
    setAsked(false)
    setOpens(opens + 1)
  }
  const outputNote = prefs.device && outputText(output, prefs.device.label)
  const useDevice = prefs.device && output !== 'ok' && output !== 'gone' && (
    <button
      type="button"
      className="btn small sound-use"
      title={outputError ?? outputNote ?? undefined}
      onClick={() => {
        setOutputError(null)
        speaker.current?.use(true).catch((err: unknown) => setOutputError(noNames(err)))
      }}
    >
      Use {prefs.device.label}
    </button>
  )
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
      {useDevice}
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
      <Menu key={opens} defaultOpen={opens > 0} label="" ariaLabel="Sound settings" className="sound-menu">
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
                {shown === 'no-port' && <NoPort den={den.name} />}
                {shown === 'port-busy' && <p className="small">Stop that program, then select Try again.</p>}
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
              state={output}
              error={outputError}
              onError={setOutputError}
              onNames={() => speaker.current?.route()}
              onSelect={(device) => {
                change({ device })
                setOutput('ok')
                setOutputError(null)
                speaker.current?.setDevice(device)
              }}
            >
              {outputNote && (
                <p className="warn-text" role="status">
                  {outputNote}
                </p>
              )}
              {useDevice}
            </Output>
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

function NoPort({ den }: { den: string }) {
  return (
    <div className="stack small">
      <p>
        The den is older than the sound support, and its container has no port for the sound. A clone of the den has the port and all
        files. Select Clone… on the page of the den, or run this command on your computer.
      </p>
      <CopyField label="Command" value={`knoll den clone ${den}`} />
      <p>Then open the clone and select Sound there.</p>
    </div>
  )
}

interface OutputProps {
  device: OutputDevice | null
  state: OutputState
  error: string | null
  onError: (error: string | null) => void
  /** The browser gives the names of the devices now. */
  onNames: () => void
  onSelect: (device: OutputDevice | null) => void
  /** What the user can do for the selected device. */
  children: ReactNode
}

/** The output device of this computer. */
function Output({ device, state, error, onError, onNames, onSelect, children }: OutputProps) {
  const [devices, setDevices] = useState<OutputDevice[]>([])

  useEffect(() => {
    let gone = false
    const load = () => void outputDevices().then((d) => !gone && setDevices(d))
    load()
    navigator.mediaDevices?.addEventListener?.('devicechange', load)
    return () => {
      gone = true
      navigator.mediaDevices?.removeEventListener?.('devicechange', load)
    }
  }, [state]) // a change of the state can come from a new permission

  if (!canSelectOutput()) return <p className="muted small">The sound follows the output of the system: this browser cannot select a device.</p>
  if (!navigator.mediaDevices) {
    return (
      <p className="muted small">
        The sound uses the system default. This page has no HTTPS, so the browser gives no list of devices.
      </p>
    )
  }
  const picker = hasOutputPicker()
  const show = async () => {
    onError(null)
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
      onNames()
      const list = await outputDevices()
      setDevices(list)
      if (list.length === 0) onError('The browser gives no list of output devices.')
    } catch (err) {
      onError(noNames(err))
    }
  }
  const selected = device && (findOutput(devices, device) ?? device)
  const list = selected && !devices.includes(selected) ? [...devices, selected] : devices
  return (
    <div className="stack small">
      <label className="sound-row">
        <span>Output</span>
        <select value={selected?.id ?? ''} onChange={(e) => onSelect(list.find((d) => d.id === e.target.value) ?? null)}>
          <option value="">System default</option>
          {list.map((d) => (
            <option key={d.id} value={d.id}>
              {d.label}
            </option>
          ))}
        </select>
      </label>
      {children}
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
