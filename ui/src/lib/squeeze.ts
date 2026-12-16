import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'

/** The last squeeze level. Each table names what its levels drop; past the last level the card scrolls. */
export const SQUEEZE_MAX = 5

/** Pixels of room above the measured width before a level goes back down: no flicker from rounding. */
export const SQUEEZE_SLACK = 2

export interface Squeeze {
  level: number
  /** need[l]: the width of the table at level l, measured while it was too wide. */
  need: readonly (number | undefined)[]
  /** Level 5 and still too wide: the table scrolls in its card. */
  scroll: boolean
}

export const NO_SQUEEZE: Squeeze = { level: 0, need: [], scroll: false }

/** One step: too wide goes one level up; down only with SQUEEZE_SLACK more room than the lower level needed. */
export function squeezeStep(s: Squeeze, room: number, width: number): Squeeze {
  if (width > room) {
    const need = [...s.need]
    need[s.level] = width
    if (s.level >= SQUEEZE_MAX) return s.scroll && s.need[s.level] === width ? s : { level: SQUEEZE_MAX, need, scroll: true }
    return { level: s.level + 1, need, scroll: false }
  }
  const lower = s.need[s.level - 1]
  if (s.level > 0 && lower !== undefined && room >= lower + SQUEEZE_SLACK) return { level: s.level - 1, need: s.need, scroll: false }
  return s.scroll ? { ...s, scroll: false } : s
}

/** The node name cap at level 5: the widest node name less the overflow (CSS keeps a minimum). */
export function nodeCap(widest: number, overflow: number): number {
  return Math.max(0, Math.floor(widest - overflow))
}

/** The card layout below 900 px shows each row in full: no squeeze there. */
const CARDS_QUERY = '(max-width: 899px)'

/** The squeeze of a table in its card from real widths; new `content` starts at level 0. Steps run before the paint. */
export function useSqueeze(wrap: RefObject<HTMLElement | null>, table: RefObject<HTMLElement | null>, content: string): Squeeze {
  const [squeeze, setSqueeze] = useState(NO_SQUEEZE)
  // Counts the size changes of the card and the table (other window width, usage bars that come later).
  const [sizes, setSizes] = useState(0)
  const seen = useRef(content)

  useEffect(() => {
    const w = wrap.current
    const t = table.current
    if (!w || !t || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => setSizes((n) => n + 1))
    ro.observe(w)
    ro.observe(t)
    return () => ro.disconnect()
    // content: a table that renders after its data (no table at the first effect) gets its observer then.
  }, [wrap, table, content])

  useLayoutEffect(() => {
    const w = wrap.current
    const t = table.current
    if (!w || !t) return
    const cards = !!window.matchMedia?.(CARDS_QUERY).matches
    // New content at level 0 measures at once; at a higher level it first renders level 0.
    const restart = cards || (seen.current !== content && squeeze.level > 0)
    const from = seen.current === content ? squeeze : NO_SQUEEZE
    seen.current = content
    t.style.removeProperty('--node-max')
    if (!restart && from.level === SQUEEZE_MAX) {
      const overflow = t.offsetWidth - w.clientWidth
      if (overflow > 0) {
        const widest = Math.max(0, ...[...t.querySelectorAll<HTMLElement>('.node-link')].map((a) => a.scrollWidth))
        t.style.setProperty('--node-max', `${nodeCap(widest, overflow)}px`)
      }
    }
    const next = restart ? NO_SQUEEZE : squeezeStep(from, w.clientWidth, t.offsetWidth)
    if (next !== squeeze) setSqueeze(next)
  }, [wrap, table, content, squeeze, sizes])

  return squeeze
}
