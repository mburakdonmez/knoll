import { useCallback, useEffect, useState } from 'react'
import { Link } from 'wouter'
import type { UpdateRun } from '../api/types'
import { recentRun, runResult, storedIds, storeId, TOASTED_RUNS_KEY, useUpdates } from '../lib/updates'
import { Toast } from './Toast'

/**
 * One toast for each finished update run, the first time the page sees it. The ids that showed
 * their toast stay in localStorage, so a reload does not show it again.
 */
export function UpdateRunToast() {
  const run = useUpdates()?.status?.run
  const [seen, setSeen] = useState<string | null>(null)
  const [toast, setToast] = useState<UpdateRun | null>(null)
  if (recentRun(run) && run.id !== seen && !storedIds(TOASTED_RUNS_KEY).includes(run.id)) {
    setSeen(run.id)
    setToast(run)
  }
  useEffect(() => {
    if (seen) storeId(TOASTED_RUNS_KEY, seen)
  }, [seen])
  const close = useCallback(() => setToast(null), [])

  if (!toast) return null
  const ok = toast.state === 'succeeded'
  return (
    <Toast tone={ok ? 'ok' : 'error'} onClose={close}>
      <span>{runResult(toast)}</span>
      {!ok && (
        <Link
          href="/settings#updates"
          className="toast-link"
          onClick={() => {
            close()
            document.getElementById('updates')?.scrollIntoView?.({ block: 'start', behavior: 'smooth' })
          }}
        >
          Details
        </Link>
      )}
    </Toast>
  )
}
