import { useEffect, useRef } from 'react'

const SELECTED = '[aria-selected="true"]'

/**
 * Give the ref to the tab list. `content` changes when the page shows the tab list, and when the list gets
 * wider, for example with one more tab.
 */
export function useTabFocus(tab: string, content: boolean | number) {
  const list = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const strip = list.current
    // Focus inside the tab list follows the selected tab: after a key, and after Back or Forward.
    if (strip?.contains(document.activeElement)) strip.querySelector<HTMLElement>(SELECTED)?.focus({ preventScroll: true })
  }, [tab])
  useEffect(() => {
    const strip = list.current
    const el = strip?.querySelector(SELECTED)
    if (!strip || !el) return
    // On a narrow screen the strip scrolls. Not scrollIntoView: it also scrolls the page.
    const box = strip.getBoundingClientRect()
    const own = el.getBoundingClientRect()
    if (own.left < box.left) strip.scrollLeft += own.left - box.left
    else if (own.right > box.right) strip.scrollLeft += own.right - box.right
  }, [tab, content])
  return list
}
