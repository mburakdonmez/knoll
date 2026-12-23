import type { KeyboardEvent } from 'react'

/** The tab that a key in a tab list selects. The browser then does nothing with the key. */
export function tabForKey<T>(e: KeyboardEvent, tabs: readonly T[], selected: T): T | undefined {
  // With a modifier the key is a shortcut of the browser, for example Back.
  if (e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return undefined
  const i = tabs.indexOf(selected)
  let next: T | undefined
  if (e.key === 'ArrowRight') next = tabs[(i + 1) % tabs.length]
  else if (e.key === 'ArrowLeft') next = tabs.at(i - 1)
  else if (e.key === 'Home') next = tabs[0]
  else if (e.key === 'End') next = tabs.at(-1)
  if (next) e.preventDefault()
  return next
}
