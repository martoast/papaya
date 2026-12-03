// A bottom sheet as T3's on a phone (18-mobile 18.8 "web equivalent"):
// rounded top, a 36×5 grabber, a height fraction (detent) that drags up to
// full height and down to dismiss; the backdrop or Escape closes it; focus
// stays inside while it is open and returns where it was. Never "back".

import './sheet.css'
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

const DISMISS = 0.25 // dragged down past a quarter of its height: closes

/**
 * @param {{open: boolean, onClose: () => void, title: string, detent?: number,
 *   action?: {label: string, onSelect: () => void}|null, children: any}} p
 */
export function Sheet({ open, onClose, title, detent = 0.65, action = null, children }) {
  const panel = useRef(null)
  const drag = useRef(null)
  const [full, setFull] = useState(false)
  const back = useRef(null)

  useLayoutEffect(() => {
    if (!open) return
    back.current = document.activeElement
    setFull(false)
    const first = panel.current?.querySelector('[data-sheet-focus], button, [href], input, select, [tabindex]:not([tabindex="-1"])')
    first?.focus({ preventScroll: true })
    return () => back.current?.focus?.({ preventScroll: true })
  }, [open])

  useEffect(() => {
    if (!open) return
    const onKey = (e) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        onClose()
      } else if (e.key === 'Tab') {
        const all = [...(panel.current?.querySelectorAll('button:not([disabled]), [href], input, select, [tabindex]:not([tabindex="-1"])') ?? [])]
        if (!all.length) return
        const i = all.indexOf(document.activeElement)
        if (e.shiftKey && i <= 0) {
          e.preventDefault()
          all[all.length - 1].focus()
        } else if (!e.shiftKey && i === all.length - 1) {
          e.preventDefault()
          all[0].focus()
        }
      }
    }
    document.addEventListener('keydown', onKey, true)
    return () => document.removeEventListener('keydown', onKey, true)
  }, [open, onClose])

  if (!open) return null

  const onDown = (e) => {
    drag.current = { y0: e.clientY, t0: performance.now(), h: panel.current?.getBoundingClientRect().height || 1, dy: 0 }
    e.currentTarget.setPointerCapture?.(e.pointerId)
  }
  const onMove = (e) => {
    const d = drag.current
    if (!d) return
    d.dy = e.clientY - d.y0
    if (panel.current) {
      panel.current.style.transition = 'none'
      panel.current.style.transform = d.dy > 0 ? `translateY(${d.dy}px)` : ''
    }
  }
  const onUp = () => {
    const d = drag.current
    drag.current = null
    if (!d || !panel.current) return
    panel.current.style.transition = ''
    panel.current.style.transform = ''
    const speed = d.dy / Math.max(1, performance.now() - d.t0) // px per ms
    if (d.dy > d.h * DISMISS || speed > 0.8) onClose()
    else if (d.dy < -40 || speed < -0.6) setFull(true)
  }

  return (
    <div class="sheet-layer" onPointerDown={(e) => e.target === e.currentTarget && onClose()}>
      <section
        class="sheet"
        role="dialog"
        aria-modal="true"
        aria-label={title}
        ref={panel}
        data-full={full ? 'true' : undefined}
        style={{ '--sheet-detent': String(detent) }}
      >
        <div class="sheet-handle" onPointerDown={onDown} onPointerMove={onMove} onPointerUp={onUp} onPointerCancel={onUp}>
          <span class="sheet-grabber" aria-hidden="true" />
          <div class="sheet-head">
            <h2 class="sheet-title">{title}</h2>
            {action ? (
              <button type="button" class="sheet-action" onClick={action.onSelect}>
                {action.label}
              </button>
            ) : null}
          </div>
        </div>
        <div class="sheet-body">{children}</div>
      </section>
    </div>
  )
}
