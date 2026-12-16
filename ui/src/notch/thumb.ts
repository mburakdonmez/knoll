import type { NotchItem } from './bridge'

/**
 * What the thumbnail slot of a row shows: the live preview, or a static
 * placeholder. `shell`: a shell den. `loading`: no screenshot yet.
 * `off`: Desktop previews is off. `failed`: the screenshot fetch failed.
 */
export type ThumbKind = 'image' | 'shell' | 'loading' | 'off' | 'failed'

export function thumbKind(item: Pick<NotchItem, 'kind' | 'preview'>, image: string | undefined, failed: boolean): ThumbKind {
  if (item.kind === 'shell') return 'shell'
  if (!item.preview) return 'off'
  if (image) return 'image'
  return failed ? 'failed' : 'loading'
}

export const THUMB_LABEL: Record<Exclude<ThumbKind, 'image'>, string> = {
  shell: 'Shell den',
  loading: 'Loading preview',
  off: 'Desktop den',
  failed: 'No preview',
}
