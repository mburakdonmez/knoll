// Hover marks and tooltips for the notch page: CSS styles [data-hover], not :hover. The native
// panel is not key, so WebKit gets no mouse moves, :hover sticks after a click and `title` never shows.

declare global {
  interface Window {
    /** Called by the native panel for every pointer move; null when the pointer leaves the list. */
    __notchPointer?: (x: number | null, y?: number) => string
  }
}

/** The pointer rests this long on a labelled element before its tooltip shows. */
export const TIP_DELAY_MS = 500
const TIP_GAP = 6
const TIP_MARGIN = 4

let marked: Element[] = []
let tipFor: Element | null = null
let tipTimer: ReturnType<typeof setTimeout> | undefined
let tipShown = false
let tipMuted = false // after a click, until the pointer reaches another element

/** Marks the element at (x, y) and its ancestors with data-hover, and returns its CSS cursor. */
export function pointerAt(x: number | null, y = 0): string {
  const chain: Element[] = []
  for (let n = x === null ? null : document.elementFromPoint(x, y); n; n = n.parentElement) chain.push(n)
  for (const n of marked) if (!chain.includes(n)) n.removeAttribute('data-hover')
  for (const n of chain) if (!n.hasAttribute('data-hover')) n.setAttribute('data-hover', '')
  marked = chain
  restTip(chain[0]?.closest('[data-tip], button[aria-label]') ?? null)
  return chain.length > 0 ? getComputedStyle(chain[0]).cursor : ''
}

// Each move restarts the wait; another element hides the tooltip at once.
function restTip(target: Element | null): void {
  if (target !== tipFor) {
    hideTip()
    tipFor = target
    tipMuted = false
  } else if (tipShown || tipMuted) {
    return
  }
  clearTimeout(tipTimer)
  if (target) tipTimer = setTimeout(showTip, TIP_DELAY_MS)
}

function hideTip(): void {
  clearTimeout(tipTimer)
  tipShown = false
  document.querySelector('.notch-tip')?.removeAttribute('data-show')
}

function showTip(): void {
  if (!tipFor?.isConnected) return
  let tip = document.querySelector<HTMLElement>('.notch-tip')
  if (!tip) {
    tip = document.createElement('div')
    tip.className = 'notch-tip'
    tip.setAttribute('aria-hidden', 'true') // the element keeps its aria-label
    document.body.append(tip)
  }
  tip.textContent = tipFor.getAttribute('data-tip') ?? tipFor.getAttribute('aria-label')
  tip.style.left = '0px' // measure at full width
  const at = placeTip(tipFor.getBoundingClientRect(), tip.getBoundingClientRect(), {
    width: window.innerWidth,
    height: window.innerHeight,
  })
  tip.style.left = `${at.left}px`
  tip.style.top = `${at.top}px`
  tip.setAttribute('data-show', at.below ? 'below' : 'above')
  tipShown = true
}

interface Size {
  width: number
  height: number
}

/** Above the target, else below it; centered, but always inside the view. */
export function placeTip(
  target: { left: number; right: number; top: number; bottom: number },
  tip: Size,
  view: Size,
): { left: number; top: number; below: boolean } {
  let top = target.top - TIP_GAP - tip.height
  const below = top < TIP_MARGIN
  if (below) top = Math.min(target.bottom + TIP_GAP, view.height - TIP_MARGIN - tip.height)
  const left = Math.min((target.left + target.right - tip.width) / 2, view.width - TIP_MARGIN - tip.width)
  return { left: Math.max(left, TIP_MARGIN), top: Math.max(top, TIP_MARGIN), below }
}

/** Lets the native panel move the marks; in a browser, mouse events move them. A click hides the tooltip. */
export function installPointer(w: Window = window): void {
  w.__notchPointer = pointerAt
  w.document.addEventListener('mousemove', (e) => pointerAt(e.clientX, e.clientY))
  w.document.addEventListener('mouseout', (e) => {
    if (e.relatedTarget === null) pointerAt(null)
  })
  w.document.addEventListener(
    'mousedown',
    () => {
      hideTip()
      tipMuted = true
    },
    true,
  )
}
