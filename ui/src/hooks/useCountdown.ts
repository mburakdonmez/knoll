import { useEffect, useRef, useState } from 'react'

/**
 * Counts down from `seconds` once a second while the component is mounted,
 * and calls `onDone` at 0. Mount again to start again.
 */
export function useCountdown(seconds: number, onDone: () => void): number {
  const [left, setLeft] = useState(seconds)
  const done = useRef(onDone)
  useEffect(() => {
    done.current = onDone
  })

  useEffect(() => {
    const end = Date.now() + seconds * 1000
    const timer = window.setInterval(() => {
      const rest = Math.max(0, Math.ceil((end - Date.now()) / 1000))
      setLeft(rest)
      if (rest === 0) {
        window.clearInterval(timer)
        done.current()
      }
    }, 1000)
    return () => window.clearInterval(timer)
  }, [seconds])

  return left
}
