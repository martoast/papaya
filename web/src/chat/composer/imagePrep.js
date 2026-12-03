// Fitting an image to the hub's limits before it uploads (T3:
// imageCompression.ts / composerImageFit.ts): an image the hub takes as it
// is (one of its types, within its bytes and its longest edge) goes as it is,
// so transparency and animation survive; anything else is drawn again at
// most maxImageEdge on its longest edge and encoded (JPEG, or PNG when it
// really has transparency; never WebP, which the hub refuses) at falling
// quality, then smaller, until it fits maxImageBytes. HEIC/HEIF and WebP
// become JPEG (or PNG).

/** The size to draw w×h at, so its longest edge is at most maxEdge. */
export function fitDims(w, h, maxEdge) {
  const long = Math.max(w, h)
  if (long <= maxEdge) return { w, h }
  const k = maxEdge / long
  return { w: Math.max(1, Math.round(w * k)), h: Math.max(1, Math.round(h * k)) }
}

export const QUALITIES = [0.85, 0.78, 0.68]
const isHeic = (f) => /image\/hei[cf]/i.test(f.type || '') || /\.(heic|heif)$/i.test(f.name || '')
const rename = (name, ext) => String(name || 'image').replace(/\.[^.]+$/, '') + ext

function toBlob(canvas, type, q) {
  return new Promise((resolve) => canvas.toBlob((b) => resolve(b), type, q))
}

/** Whether an image has see-through pixels (a sample of it): those stay PNG, the rest go JPEG. */
function hasAlpha(bmp) {
  try {
    const n = 64
    const c = document.createElement('canvas')
    c.width = n
    c.height = n
    const g = c.getContext('2d', { willReadFrequently: true })
    g.drawImage(bmp, 0, 0, n, n)
    const d = g.getImageData(0, 0, n, n).data
    for (let i = 3; i < d.length; i += 4) if (d[i] < 255) return true
    return false
  } catch {
    return true
  }
}

/** Fits an image File to the limits; resolves with the File to upload. */
export async function prepareImage(file, limits) {
  const heic = isHeic(file)
  const known = limits.imageTypes.includes(String(file.type || '').toLowerCase())
  let bmp
  try {
    bmp = await createImageBitmap(file)
  } catch {
    if (heic) throw new Error('This HEIC photo cannot be converted in this browser; share it as JPEG (on an iPhone: Settings › Camera › Formats › Most Compatible).')
    throw new Error('The image cannot be read.')
  }
  try {
    if (known && !heic && file.size <= limits.maxImageBytes && Math.max(bmp.width, bmp.height) <= limits.maxImageEdge) return file
    // The hub takes PNG, JPEG and GIF (no WebP): transparency stays PNG, the rest is JPEG.
    const alpha = /png|webp|gif|avif/i.test(file.type || '') && hasAlpha(bmp)
    const type = alpha ? 'image/png' : 'image/jpeg'
    let { w, h } = fitDims(bmp.width, bmp.height, limits.maxImageEdge)
    for (let shrink = 0; shrink < 6; shrink++) {
      const canvas = document.createElement('canvas')
      canvas.width = w
      canvas.height = h
      const g = canvas.getContext('2d')
      if (!alpha) {
        g.fillStyle = '#fff'
        g.fillRect(0, 0, w, h)
      }
      g.drawImage(bmp, 0, 0, w, h)
      // PNG has no quality: one try per size.
      for (const q of type === 'image/png' ? [undefined] : QUALITIES) {
        const blob = await toBlob(canvas, type, q)
        if (blob && blob.size <= limits.maxImageBytes) return new File([blob], rename(file.name, type === 'image/png' ? '.png' : '.jpg'), { type })
      }
      w = Math.max(1, Math.round(w * 0.8))
      h = Math.max(1, Math.round(h * 0.8))
    }
    throw new Error('The image is too large to send even when made smaller.')
  } finally {
    bmp.close?.()
  }
}
