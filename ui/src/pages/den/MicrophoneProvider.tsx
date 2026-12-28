import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { ApiError } from '../../api/client'
import type { Den } from '../../api/types'
import { useApp } from '../../app-context'
import { can } from '../../lib/allowed'
import { loadMicrophone, Microphone, saveMicrophone, type MicrophoneState } from '../../lib/microphone'
import { screenPath, useScreenPoppedOut } from '../../lib/screenWindow'
import type { OutputDevice as Device } from '../../lib/speaker'
import { MicrophoneContext } from './microphoneContext'
import { endText } from './microphoneText'
import { NoServer } from './SoundControl'

/** The time between two questions for the den while the microphone is on. */
const WATCH_MS = 5000

interface MicrophoneProviderProps {
  nodeId: string
  den: Den
  /** This is the pop-out window of the display. */
  popout?: boolean
  children: ReactNode
}

/**
 * Has the microphone of the user for the den of a page, and shows its sign. It is above the display, which goes away with
 * the den, so that the sign can say why the microphone is off. The microphone is off until turnOn, and off again after
 * each end: nothing else makes a Microphone. Mount it with a key for the den.
 */
export function MicrophoneProvider({ nodeId, den, popout = false, children }: MicrophoneProviderProps) {
  const { client } = useApp()
  const [device, setDevice] = useState(loadMicrophone)
  const [state, setState] = useState<MicrophoneState>({ kind: 'off' })
  /** The name of the device of state. */
  const [name, setName] = useState('')
  const microphone = useRef<Microphone | null>(null)
  const level = useRef<HTMLSpanElement>(null)
  const denId = den.id
  const active = state.kind !== 'off'

  const running = den.state === 'running'
  const mayUse = can(den.allowed, 'use')
  const poppedOut = useScreenPoppedOut(screenPath(nodeId, denId)) && !popout
  useEffect(() => {
    if (!running) microphone.current?.close('den-stopped')
    else if (!mayUse) microphone.current?.close('no-use')
    else if (poppedOut) microphone.current?.close()
  }, [running, mayUse, poppedOut])
  // The page of the den closes, or the den changes.
  useEffect(() => () => microphone.current?.close(), [])

  // The page asks for the den only while it is visible, and keeps the old rights after an error. A person who speaks often
  // looks at another page.
  useEffect(() => {
    if (!active) return
    const ctl = new AbortController()
    const watch = window.setInterval(() => {
      client.den(nodeId, denId, ctl.signal).then(
        (d) => {
          if (ctl.signal.aborted) return
          if (d.state !== 'running') microphone.current?.close('den-stopped')
          else if (!can(d.allowed, 'use')) microphone.current?.close('no-use')
        },
        (err: unknown) => {
          if (!ctl.signal.aborted && err instanceof ApiError && [401, 403, 404].includes(err.status)) microphone.current?.close('no-access')
        },
      )
    }, WATCH_MS)
    return () => {
      ctl.abort()
      window.clearInterval(watch)
    }
  }, [active, client, nodeId, denId])

  const select = useCallback((d: Device | null) => {
    saveMicrophone(d)
    setDevice(d)
  }, [])
  const turnOff = useCallback(() => microphone.current?.close(), [])
  const turnOn = useCallback(() => {
    microphone.current?.close()
    setName(device?.label ?? 'The default microphone')
    microphone.current = new Microphone({
      url: (codec) => client.wsUrl(nodeId, denId, 'audio/microphone', { codec }),
      device,
      onState: setState,
      onLevel: (peak) => {
        // From -60 dB to the loudest sound.
        if (level.current) level.current.style.transform = `scaleX(${Math.max(0, 1 + Math.log10(peak + 1e-9) / 3)})`
      },
      onDevice: select,
    })
  }, [client, nodeId, denId, device, select])
  const controls = useMemo(() => ({ state, device, select, turnOn, turnOff }), [state, device, select, turnOn, turnOff])

  return (
    <MicrophoneContext.Provider value={controls}>
      {children}
      {state.kind !== 'off' ? (
        <Sign live={state.kind === 'on'}>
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
        </Sign>
      ) : (
        state.why && (
          <Sign alert>
            <div className="mic-text">
              <strong>Microphone off.</strong> {endText(state.why, name)}
              {state.why === 'no-server' && <NoServer again="Turn on the microphone" />}
            </div>
            <button type="button" className="btn small" onClick={() => setState({ kind: 'off' })}>
              Close
            </button>
          </Sign>
        )
      )}
    </MicrophoneContext.Provider>
  )
}

const watchDialogs = (changed: () => void) => {
  const watch = new MutationObserver(changed)
  watch.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['open'] })
  return () => watch.disconnect()
}
/** The open dialog, else the page. An open dialog takes the clicks from everything that is not in it. */
const topPlace = () => [...document.querySelectorAll('dialog[open]')].at(-1) ?? document.body

/** The sign of the microphone. It shows in each tab of the den, over an open dialog, and in the pop-out window. */
function Sign({ live = false, alert = false, children }: { live?: boolean; alert?: boolean; children: ReactNode }) {
  const place = useSyncExternalStore(watchDialogs, topPlace)
  return createPortal(
    <div className={`mic-sign${live ? ' live' : ''}`} role={alert ? 'alert' : 'status'}>
      {children}
    </div>,
    place,
  )
}
