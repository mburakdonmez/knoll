import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import css from './notch.css?raw'
import { installPointer, placeTip, pointerAt, TIP_DELAY_MS } from './pointer'

let under: Element | null = null

beforeEach(() => {
  document.body.innerHTML = `
    <div class="row" style="cursor: pointer" data-tip="web-dev · This Mac">
      <span id="name">web-dev</span>
      <button id="del" style="cursor: pointer" aria-label="Delete"><span id="icon"></span></button>
      <button id="off" style="cursor: default" disabled></button>
    </div>
    <div id="plain"></div>`
  // jsdom has no layout: the test says what is under the pointer.
  Object.defineProperty(document, 'elementFromPoint', { configurable: true, value: () => under })
})

afterEach(() => {
  pointerAt(null)
})

const hovered = () => [...document.querySelectorAll('[data-hover]')].map((e) => e.id || e.className || e.tagName)

describe('notch pointer', () => {
  it('marks the element under the pointer and its ancestors, and gives its cursor', () => {
    under = document.getElementById('icon')
    expect(pointerAt(10, 10)).toBe('pointer')
    expect(hovered()).toEqual(['HTML', 'BODY', 'row', 'del', 'icon'])
  })

  it('moves the marks and clears them when the pointer leaves', () => {
    under = document.getElementById('del')
    pointerAt(10, 10)
    under = document.getElementById('off')
    expect(pointerAt(40, 10)).toBe('default')
    expect(hovered()).toEqual(['HTML', 'BODY', 'row', 'off'])
    expect(pointerAt(null)).toBe('')
    expect(hovered()).toEqual([])
  })

  it('follows mouse events in a browser, and the native call', () => {
    installPointer(window)
    under = document.getElementById('plain')
    document.dispatchEvent(new MouseEvent('mousemove', { clientX: 5, clientY: 5 }))
    expect(hovered()).toEqual(['HTML', 'BODY', 'plain'])
    document.dispatchEvent(new MouseEvent('mouseout', { relatedTarget: null }))
    expect(hovered()).toEqual([])
    under = document.getElementById('del')
    expect(window.__notchPointer?.(10, 10)).toBe('pointer')
  })

  it('styles hover with [data-hover] only: :hover sticks in the native panel', () => {
    const rules = css.replace(/\/\*[\s\S]*?\*\//g, '')
    expect(rules).not.toMatch(/:hover/)
    expect(rules).toMatch(/\[data-hover\]/)
  })
})

describe('notch tooltip', () => {
  const tip = () => {
    const el = document.querySelector('.notch-tip')
    return el?.hasAttribute('data-show') ? el.textContent : null
  }
  const rest = (id: string, x = 10) => {
    under = document.getElementById(id)
    pointerAt(x, 10)
  }

  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows the label after the pointer rests 500 ms on the element', () => {
    rest('icon')
    vi.advanceTimersByTime(TIP_DELAY_MS - 1)
    expect(tip()).toBeNull()
    vi.advanceTimersByTime(1)
    expect(tip()).toBe('Delete')
    expect(document.querySelector('.notch-tip')?.getAttribute('aria-hidden')).toBe('true')
  })

  it('starts the wait again at each move', () => {
    rest('icon')
    vi.advanceTimersByTime(300)
    rest('icon', 11)
    vi.advanceTimersByTime(300)
    expect(tip()).toBeNull()
    vi.advanceTimersByTime(TIP_DELAY_MS - 300)
    expect(tip()).toBe('Delete')
    rest('icon', 12)
    expect(tip()).toBe('Delete') // a move on the same element keeps it
  })

  it('hides at once when the pointer goes to another element or leaves', () => {
    rest('icon')
    vi.advanceTimersByTime(TIP_DELAY_MS)
    rest('name')
    expect(tip()).toBeNull()
    vi.advanceTimersByTime(TIP_DELAY_MS)
    expect(tip()).toBe('web-dev · This Mac')
    rest('plain')
    expect(tip()).toBeNull()
    vi.advanceTimersByTime(TIP_DELAY_MS)
    expect(tip()).toBeNull()
    rest('icon')
    vi.advanceTimersByTime(TIP_DELAY_MS)
    pointerAt(null)
    expect(tip()).toBeNull()
  })

  it('hides on a click, and stays hidden until the pointer reaches another element', () => {
    installPointer(window)
    rest('icon')
    vi.advanceTimersByTime(TIP_DELAY_MS)
    document.getElementById('del')?.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    expect(tip()).toBeNull()
    rest('icon', 11)
    vi.advanceTimersByTime(TIP_DELAY_MS * 2)
    expect(tip()).toBeNull()
    rest('name')
    vi.advanceTimersByTime(TIP_DELAY_MS)
    expect(tip()).toBe('web-dev · This Mac')
  })

  it('places the tooltip above, else below, and never outside the view', () => {
    const view = { width: 400, height: 174 }
    const tipSize = { width: 60, height: 22 }
    const at = (left: number, top: number, w = 26, h = 26) =>
      placeTip({ left, right: left + w, top, bottom: top + h }, tipSize, view)
    expect(at(100, 80)).toEqual({ left: 83, top: 52, below: false })
    expect(at(100, 20)).toEqual({ left: 83, top: 52, below: true })
    expect(at(0, 80).left).toBe(4)
    expect(at(380, 80).left).toBe(400 - 4 - 60)
    expect(at(100, 10, 26, 160)).toEqual({ left: 83, top: 174 - 4 - 22, below: true })
  })
})
