import { useCallback, useEffect } from 'react'
import { useApp } from '../app-context'
import { ErrorNote } from '../components/ErrorNote'
import { usePoll } from '../hooks/usePoll'
import { can } from '../lib/allowed'
import { screenPath, useScreenHeartbeat } from '../lib/screenWindow'
import { MicrophoneProvider } from './den/MicrophoneProvider'
import { VncViewer } from './den/VncViewer'

/** The pop-out window: only the screen of one den, no app chrome. */
export default function ScreenPage({ nodeRef, denId }: { nodeRef: string; denId: string }) {
  const { client } = useApp()
  const den = usePoll((signal) => client.den(nodeRef, denId, signal), 5000, `screen:${nodeRef}:${denId}`)
  const b = den.data
  const close = useCallback(() => window.close(), [])
  useScreenHeartbeat(screenPath(nodeRef, denId), close)

  useEffect(() => {
    if (b) document.title = b.name
  }, [b])

  return (
    <div className="screen-page">
      {!b && <ErrorNote error={den.error} onRetry={den.reload} />}
      {b && (
        <MicrophoneProvider key={`${nodeRef}/${denId}`} nodeId={nodeRef} den={b} popout>
          <VncViewer
            nodeId={nodeRef}
            den={b}
            forceViewOnly={!can(b.allowed, 'use')}
            popout
            onStart={
              can(b.allowed, 'use') && !(b.state === 'error' && b.delete_on_stop)
                ? () =>
                    void client.startDen(nodeRef, denId).then(
                      () => den.reload(),
                      () => den.reload(),
                    )
                : undefined
            }
          />
        </MicrophoneProvider>
      )}
    </div>
  )
}
