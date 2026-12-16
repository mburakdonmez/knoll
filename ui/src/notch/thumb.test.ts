import { describe, expect, it } from 'vitest'
import { thumbKind } from './thumb'

describe('notch thumbnail placeholder', () => {
  it('shows the terminal tile for a shell den, also with an image', () => {
    expect(thumbKind({ kind: 'shell', preview: false }, undefined, false)).toBe('shell')
    expect(thumbKind({ kind: 'shell', preview: true }, 'blob:x', true)).toBe('shell')
  })

  it('shows the image of a desktop den when it has one', () => {
    expect(thumbKind({ kind: 'desktop', preview: true }, 'blob:x', false)).toBe('image')
    expect(thumbKind({ kind: 'desktop', preview: true }, 'blob:x', true)).toBe('image')
  })

  it('shows loading before the first screenshot', () => {
    expect(thumbKind({ kind: 'desktop', preview: true }, undefined, false)).toBe('loading')
  })

  it('shows off when previews are off', () => {
    expect(thumbKind({ kind: 'desktop', preview: false }, undefined, false)).toBe('off')
    expect(thumbKind({ kind: 'desktop', preview: false }, 'blob:old', false)).toBe('off')
  })

  it('shows failed when the fetch failed and there is no image', () => {
    expect(thumbKind({ kind: 'desktop', preview: true }, undefined, true)).toBe('failed')
  })
})
