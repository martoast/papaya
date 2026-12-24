// How a reply starts, over the whole timeline (one set of listeners, not one
// per row): a swipe to the right on a phone, a right-click on a computer
// (Alex, 2026-12-23). The right-click keeps to messages: a link, Shift, and
// anything that is no message get the browser's own menu.

import { createPortal } from 'preact/compat'
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { ARM, gestureOf, pulled, quoteOf } from './reply.js'

const EDGE = 24 // the phone's own back swipe begins here

/** Whether something between el and row scrolls sideways itself (code, a table). */
function scrollsSideways(el, row) {
  for (let n = el; n && n !== row; n = n.parentElement) {
    if (n.scrollWidth > n.clientWidth + 1 && /auto|scroll/.test(getComputedStyle(n).overflowX)) return true
  }
  return false
}

/**
 * @param {{el: {current: HTMLElement|null}, entryOf: (id: string) => object|null, onReply: (quote: object) => void, fileUrl: (file: object) => string}} p
 */
export function ReplyGestures({ el, entryOf, onReply, fileUrl }) {
  const [menu, setMenu] = useState(null) // {x, y, quote, text, from}
  const menuEl = useRef(null)
  const props = useRef(null)
  props.current = { entryOf, onReply }

  useEffect(() => {
    const root = el.current
    if (!root) return
    const messageAt = (target) => {
      const row = target?.closest?.('.chat-row[data-item-id]')
      const quote = row && root.contains(row) ? quoteOf(props.current.entryOf(row.dataset.itemId)) : null
      return quote ? { row, quote } : null
    }

    let drag = null // {row, quote, x, y, on, armed}
    const settle = () => {
      const d = drag
      drag = null
      if (!d?.on) return
      d.row.dataset.swiping = 'back'
      d.row.style.setProperty('--swipe', '0px')
      d.row.style.setProperty('--swiped', '0')
      setTimeout(() => {
        if (d.row.dataset.swiping !== 'back') return // swiped again meanwhile
        delete d.row.dataset.swiping
        d.row.style.removeProperty('--swipe')
        d.row.style.removeProperty('--swiped')
      }, 180)
    }
    const start = (e) => {
      settle()
      if (e.touches.length !== 1) return
      const t = e.touches[0]
      if (t.clientX < EDGE || e.target.closest?.('input, textarea, audio')) return
      // A video's own time bar is dragged sideways too.
      const video = e.target.closest?.('video')
      if (video && t.clientY > video.getBoundingClientRect().bottom - 56) return
      const at = messageAt(e.target)
      if (at && !scrollsSideways(e.target, at.row)) drag = { ...at, x: t.clientX, y: t.clientY, on: false, armed: false }
    }
    const move = (e) => {
      if (!drag) return
      if (e.touches.length !== 1) return settle()
      const dx = e.touches[0].clientX - drag.x
      if (!drag.on) {
        const g = gestureOf(dx, e.touches[0].clientY - drag.y)
        if (g === 'scroll') drag = null
        if (g !== 'swipe') return
        // Words being selected are dragged over, not swiped.
        if (String(getSelection?.() ?? '')) return void (drag = null)
        drag.on = true
      }
      if (e.cancelable) e.preventDefault() // the page stays where it is
      const armed = dx >= ARM
      if (armed && !drag.armed) navigator.vibrate?.(8)
      drag.armed = armed
      drag.row.dataset.swiping = armed ? 'armed' : 'on'
      drag.row.style.setProperty('--swipe', `${pulled(dx)}px`)
      drag.row.style.setProperty('--swiped', String(Math.min(1, Math.max(0, dx) / ARM)))
    }
    const end = () => {
      const quote = drag?.on && drag.armed ? drag.quote : null
      settle()
      if (quote) props.current.onReply(quote)
    }

    let touch = false
    const down = (e) => (touch = e.pointerType === 'touch')
    const context = (e) => {
      if (touch || e.shiftKey || e.defaultPrevented || e.target.closest?.('a[href], input, textarea')) return
      const at = messageAt(e.target)
      if (!at) return
      e.preventDefault()
      const picked = String(getSelection?.() ?? '')
      const box = at.row.getBoundingClientRect()
      // From the keyboard there is no pointer: at the message.
      setMenu({ x: e.clientX || box.left + 24, y: e.clientY || box.top + 24, quote: at.quote, text: picked || at.quote.text, picked: Boolean(picked), from: document.activeElement })
    }
    root.addEventListener('touchstart', start, { passive: true })
    root.addEventListener('touchmove', move, { passive: false })
    root.addEventListener('touchend', end)
    root.addEventListener('touchcancel', settle)
    root.addEventListener('pointerdown', down, true)
    root.addEventListener('contextmenu', context)
    return () => {
      root.removeEventListener('touchstart', start)
      root.removeEventListener('touchmove', move)
      root.removeEventListener('touchend', end)
      root.removeEventListener('touchcancel', settle)
      root.removeEventListener('pointerdown', down, true)
      root.removeEventListener('contextmenu', context)
    }
  }, [])

  useLayoutEffect(() => {
    if (menu) menuEl.current?.querySelector('[role="menuitem"]')?.focus({ preventScroll: true })
  }, [menu])
  useEffect(() => {
    if (!menu) return
    const away = (e) => !menuEl.current?.contains(e.target) && setMenu(null)
    const gone = () => setMenu(null)
    document.addEventListener('pointerdown', away, true)
    document.addEventListener('wheel', gone, { passive: true })
    globalThis.addEventListener('blur', gone)
    return () => {
      document.removeEventListener('pointerdown', away, true)
      document.removeEventListener('wheel', gone)
      globalThis.removeEventListener('blur', gone)
    }
  }, [menu])
  if (!menu) return null

  const { quote } = menu
  const items = [
    { id: 'reply', label: 'Reply', run: () => onReply(quote) },
    ...(menu.text.trim() ? [{ id: 'copy', label: menu.picked ? 'Copy selection' : 'Copy text', run: () => navigator.clipboard?.writeText(menu.text)?.catch(() => {}) }] : []),
    ...(quote.file ? [{ id: 'save', label: 'Download', href: fileUrl(quote.file), name: quote.file.name }] : []),
  ]
  return createPortal(
    <div
      class="nav-menu chat-msg-menu"
      role="menu"
      aria-label="Message"
      ref={menuEl}
      style={{ left: `${Math.min(menu.x, innerWidth - 200)}px`, top: `${Math.min(menu.y, innerHeight - 36 * items.length - 24)}px` }}
      onKeyDown={(e) => {
        const all = [...e.currentTarget.querySelectorAll('[role="menuitem"]')]
        if (e.key === 'Escape' || e.key === 'Tab') {
          e.preventDefault()
          e.stopPropagation()
          setMenu(null)
          menu.from?.focus?.({ preventScroll: true })
        } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
          e.preventDefault()
          all[(all.indexOf(document.activeElement) + (e.key === 'ArrowDown' ? 1 : -1) + all.length) % all.length]?.focus()
        }
      }}
    >
      {items.map((it) =>
        it.href ? (
          <a key={it.id} role="menuitem" class="nav-menu-item chat-msg-menu-link" href={it.href} download={it.name || true} onClick={() => setMenu(null)}>
            {it.label}
          </a>
        ) : (
          <button
            key={it.id}
            type="button"
            role="menuitem"
            class="nav-menu-item"
            onClick={() => {
              setMenu(null)
              it.run()
            }}
          >
            {it.label}
          </button>
        ),
      )}
    </div>,
    document.body,
  )
}
