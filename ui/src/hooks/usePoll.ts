import { useCallback, useEffect, useRef, useState } from 'react'

interface PollState<T> {
  key: string
  data?: T
  error?: unknown
}

export interface Poll<T> {
  data?: T
  error?: unknown
  loading: boolean
  reload: () => void
  mutate: (fn: (prev: T | undefined) => T | undefined) => void
}

/**
 * Loads `load()` now and every `intervalMs` while the page is visible.
 * A new `key` drops the old data and starts again. 0 disables polling.
 */
export function usePoll<T>(load: (signal: AbortSignal) => Promise<T>, intervalMs: number, key: string): Poll<T> {
  const [state, setState] = useState<PollState<T>>({ key })
  const [nonce, setNonce] = useState(0)
  const loadRef = useRef(load)
  useEffect(() => {
    loadRef.current = load
  })

  useEffect(() => {
    const ctl = new AbortController()
    let timer: number | undefined
    let inflight = false

    const schedule = () => {
      window.clearTimeout(timer)
      if (intervalMs > 0 && !ctl.signal.aborted) timer = window.setTimeout(tick, intervalMs)
    }
    const run = async () => {
      if (inflight) return
      inflight = true
      window.clearTimeout(timer)
      try {
        const data = await loadRef.current(ctl.signal)
        if (!ctl.signal.aborted) setState({ key, data })
      } catch (error) {
        if (!ctl.signal.aborted) setState((s) => ({ key, data: s.key === key ? s.data : undefined, error }))
      } finally {
        inflight = false
      }
      schedule()
    }
    const tick = () => {
      if (document.hidden) schedule()
      else void run()
    }
    const onVisible = () => {
      if (!document.hidden) void run()
    }

    void run()
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      ctl.abort()
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [key, intervalMs, nonce])

  const reload = useCallback(() => setNonce((n) => n + 1), [])
  const mutate = useCallback(
    (fn: (prev: T | undefined) => T | undefined) =>
      setState((s) => (s.key === key ? { ...s, data: fn(s.data) } : s)),
    [key],
  )

  const current: PollState<T> = state.key === key ? state : { key }
  return {
    data: current.data,
    error: current.error,
    loading: current.data === undefined && current.error === undefined,
    reload,
    mutate,
  }
}
