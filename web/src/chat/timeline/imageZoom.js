// Keep gestures inside the image surface. Coordinates are relative to the
// centre of the fitted image so the detail between the fingers stays put.
export function bindImageZoom(stage, image) {
  const points = new Map()
  let scale = 1, x = 0, y = 0
  let width, height, centreX, centreY, fittedW, fittedH
  let start = null, tap = null, lastTap = null
  const clamp = (v, limit) => Math.max(-limit, Math.min(limit, v))
  const paint = () => {
    x = clamp(x, Math.max(0, (fittedW * scale - width) / 2))
    y = clamp(y, Math.max(0, (fittedH * scale - height) / 2))
    image.style.transform = `translate3d(${x}px,${y}px,0) scale(${scale})`
    stage.dataset.zoomed = String(scale > 1)
  }
  function measure() {
    const box = stage.getBoundingClientRect()
    width = box.width
    height = box.height
    centreX = box.left + width / 2
    centreY = box.top + height / 2
    fittedW = image.offsetWidth
    fittedH = image.offsetHeight
    paint()
    rebase()
  }
  const point = (e) => ({ x: e.clientX - centreX, y: e.clientY - centreY })
  const distance = (a, b) => Math.hypot(a.x - b.x, a.y - b.y)
  function gesture() {
    const [a, b] = points.values()
    if (!a) return null
    if (!b) return { ...a, span: 0 }
    return { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2, span: Math.max(1, distance(a, b)) }
  }
  function rebase() {
    start = { centre: gesture(), x, y, scale }
  }
  function down(e) {
    if (e.button !== 0 || points.size >= 2) return
    stage.setPointerCapture(e.pointerId)
    points.set(e.pointerId, point(e))
    tap = points.size === 1 ? point(e) : null
    if (!tap) lastTap = null
    rebase()
  }
  function move(e) {
    if (!points.has(e.pointerId)) return
    const p = point(e)
    if (tap && distance(tap, p) > 6) tap = lastTap = null
    points.set(e.pointerId, p)
    const cur = gesture()
    const prev = start.centre
    scale = prev.span ? Math.max(1, Math.min(8, start.scale * cur.span / prev.span)) : start.scale
    x = cur.x - (prev.x - start.x) * scale / start.scale
    y = cur.y - (prev.y - start.y) * scale / start.scale
    paint()
  }
  function finish(e) {
    if (!points.delete(e.pointerId)) return
    if (e.type === 'pointerup' && tap && !points.size && distance(tap, point(e)) < 7) {
      if (lastTap && e.timeStamp - lastTap.at < 320 && distance(tap, lastTap) < 30) {
        scale = scale > 1 ? 1 : 2.5
        x = tap.x * (1 - scale)
        y = tap.y * (1 - scale)
        paint()
        lastTap = null
      } else lastTap = { ...tap, at: e.timeStamp }
    } else lastTap = null
    tap = null
    rebase()
  }
  // Safari also emits proprietary gesture events during a pinch.
  const prevent = (e) => e.preventDefault()
  const events = { pointerdown: down, pointermove: move, pointerup: finish, pointercancel: finish,
    lostpointercapture: finish, gesturestart: prevent, gesturechange: prevent, gestureend: prevent, contextmenu: prevent }
  for (const [name, fn] of Object.entries(events)) stage.addEventListener(name, fn, { passive: false })
  const observer = new ResizeObserver(measure)
  observer.observe(stage)
  observer.observe(image)
  measure()
  return () => {
    observer.disconnect()
    for (const [name, fn] of Object.entries(events)) stage.removeEventListener(name, fn)
  }
}
