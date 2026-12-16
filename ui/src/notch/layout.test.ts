import { describe, expect, it } from 'vitest'
import { contentHeight, ROW_HEIGHT } from './layout'

describe('notch layout', () => {
  it('has one row height of 64 for all rows', () => {
    expect(ROW_HEIGHT).toBe(64)
  })

  it('shows the empty row when there are no items', () => {
    expect(contentHeight(0, 0)).toBe(6 + 40 + 40)
    expect(contentHeight(0, 3)).toBe(6 + 40 + 28 + 40)
  })

  it('adds the rows for 1 to 10 items, and the +N row', () => {
    for (let n = 1; n <= 10; n++) {
      expect(contentHeight(n, 0)).toBe(6 + n * 64 + 40)
      expect(contentHeight(n, 2)).toBe(6 + n * 64 + 28 + 40)
    }
  })
})
