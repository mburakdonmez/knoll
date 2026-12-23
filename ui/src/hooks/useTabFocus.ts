import { useEffect, useRef } from 'react'

/** Give the ref to the tab list. `shown`: the page shows the tab list now. */
export function useTabFocus(tab: string, shown: boolean) {
  const list = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const strip = list.current
    const el = strip?.querySelector<HTMLElement>('[aria-selected="true"]')
    if (!strip || !el) return
    // Focus inside the tab list follows the selected tab: after a key, and after Back or Forward.
    if (strip.contains(document.activeElement)) el.focus({ preventScroll: true })
    // On a narrow screen the strip scrolls. Not scrollIntoView: it also scrolls the page.
    const box = strip.getBoundingClientRect()
    const own = el.getBoundingClientRect()
    if (own.left < box.left) strip.scrollLeft += own.left - box.left
    else if (own.right > box.right) strip.scrollLeft += own.right - box.right
  }, [tab, shown])
  return list
}
