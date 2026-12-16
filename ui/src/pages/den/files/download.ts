import { saveBlob } from '../../../lib/format'

interface SaveHandle {
  createWritable(): Promise<WritableStream<Uint8Array>>
}
type SavePicker = (opts: { suggestedName: string }) => Promise<SaveHandle>

/** File name from `Content-Disposition: attachment; filename="x.tar.gz"`. */
export function dispositionName(res: Response): string | null {
  const m = /filename="([^"]+)"/.exec(res.headers.get('Content-Disposition') ?? '')
  return m ? m[1] : null
}

/**
 * Saves a download. With showSaveFilePicker (Chromium) the body streams to
 * disk; the picker opens first, because it needs the click. Elsewhere the
 * body becomes a Blob and the browser saves it.
 * Gives false when the user closes the picker.
 */
export async function saveDownload(name: string, open: () => Promise<Response>): Promise<boolean> {
  const picker: SavePicker | undefined =
    'showSaveFilePicker' in window && typeof window.showSaveFilePicker === 'function'
      ? (window.showSaveFilePicker as SavePicker)
      : undefined
  if (picker) {
    let handle: SaveHandle
    try {
      handle = await picker.call(window, { suggestedName: name })
    } catch (err) {
      if (err instanceof DOMException && err.name === 'AbortError') return false
      throw err
    }
    const res = await open()
    const out = await handle.createWritable()
    if (res.body) {
      await res.body.pipeTo(out)
    } else {
      const w = out.getWriter()
      await w.write(new Uint8Array(await res.arrayBuffer()))
      await w.close()
    }
    return true
  }
  const res = await open()
  saveBlob(await res.blob(), dispositionName(res) ?? name)
  return true
}
