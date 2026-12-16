// Fixed vertical layout of the notch panel in CSS px. The native app computes
// the WebView height with the same numbers, so the page must match exactly.

export const PANEL_WIDTH = 400
export const TOP_PADDING = 6
/** Every row has a thumbnail slot: a preview or a placeholder. */
export const ROW_HEIGHT = 64
export const MORE_ROW_HEIGHT = 28
export const EMPTY_ROW_HEIGHT = 40
export const FOOTER_HEIGHT = 40
export const THUMB_WIDTH = 96
export const THUMB_HEIGHT = 54

/** Height of the WebView content for `rows` den rows and `more` hidden dens. */
export function contentHeight(rows: number, more: number): number {
  return TOP_PADDING + (rows === 0 ? EMPTY_ROW_HEIGHT : rows * ROW_HEIGHT) + (more > 0 ? MORE_ROW_HEIGHT : 0) + FOOTER_HEIGHT
}
