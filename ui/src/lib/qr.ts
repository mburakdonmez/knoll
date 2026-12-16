// QR codes of TOTP setup pages, read in the browser. The image never leaves the browser.

/** The value of a QR code image: BarcodeDetector where the browser has it, else jsQR (its own chunk). */
export async function decodeQrImage(file: Blob): Promise<string> {
  const bitmap = await createImageBitmap(file)
  try {
    if (typeof window.BarcodeDetector === 'function') {
      const detector = new window.BarcodeDetector({ formats: ['qr_code'] })
      const found = await detector.detect(bitmap)
      if (found[0]?.rawValue) return found[0].rawValue
      throw new Error('No QR code found in the image.')
    }
    const canvas = document.createElement('canvas')
    canvas.width = bitmap.width
    canvas.height = bitmap.height
    const ctx = canvas.getContext('2d')
    if (!ctx) throw new Error('This browser cannot read the image.')
    ctx.drawImage(bitmap, 0, 0)
    const data = ctx.getImageData(0, 0, bitmap.width, bitmap.height)
    // A dynamic import keeps the decoder in its own chunk: only an upload without BarcodeDetector loads it.
    const { default: jsQR } = await import('jsqr')
    const code = jsQR(data.data, data.width, data.height)
    if (!code?.data) throw new Error('No QR code found in the image.')
    return code.data
  } finally {
    bitmap.close()
  }
}

declare global {
  interface Window {
    BarcodeDetector?: new (opts: { formats: string[] }) => { detect(src: ImageBitmapSource): Promise<{ rawValue: string }[]> }
  }
}
