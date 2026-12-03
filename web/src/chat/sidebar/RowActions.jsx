// A sidebar row's actions (17-layout.md 17.3, as T3's): a menu by
// right-click, by the "more" button (shown on hover and focus, always on
// touch), by a long press on a phone, or by the context-menu key / Shift+F10;
// a rename in place; a confirmation in place for what cannot be undone, whose
// destructive button is never the default; swipe left on a phone for the
// quick actions. Delete or Backspace on a focused row asks to delete; Up and
// Down move between rows; Enter opens one.

import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

const LONG_PRESS_MS = 500
const SWIPE_PX = 60

/** Moves focus to the previous or next row of the sidebar. */
function moveFocus(from, step) {
  const rows = [...(from.closest('.nav')?.querySelectorAll('.nav-card:not([aria-disabled]), .nav-slim:not([aria-disabled])') ?? [])]
  const at = rows.indexOf(from)
  const next = rows[at + step]
  if (next) next.focus()
}

/**
 * @param {{
 *   label: string,
 *   items: Array<{id: string, label: string, onSelect: () => void, danger?: boolean}>,
 *   rename?: {value: string, onSave: (name: string) => void}|null,
 *   confirm?: {text: string, action: string, onConfirm: () => void}|null,
 *   swipe?: Array<{id: string, label: string, onSelect: () => void, danger?: boolean}>,
 *   onDeleteKey?: (() => void)|null,
 *   children: (rowProps: object) => import('preact').VNode,
 * }} props  children renders the row's main button with rowProps spread on it
 */
export function RowActions({ label, items, rename = null, confirm = null, swipe = [], onDeleteKey = null, children }) {
  const [menu, setMenu] = useState(null) // {x, y} while open
  const [renaming, setRenaming] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const [swiped, setSwiped] = useState(false)
  const li = useRef(null)
  const menuEl = useRef(null)
  const press = useRef(null)

  const openMenu = (x, y) => {
    setSwiped(false)
    setMenu({ x, y })
  }
  const openFromButton = (el) => {
    const r = el.getBoundingClientRect()
    openMenu(r.right, r.bottom)
  }
  // The first item takes the focus as the menu is drawn, before the next key
  // (an effect runs after paint: a key pressed at once went to the row).
  useLayoutEffect(() => {
    if (menu) menuEl.current?.querySelector('[role="menuitem"]')?.focus()
  }, [menu])
  useEffect(() => {
    if (!menu) return
    const away = (e) => {
      if (!menuEl.current?.contains(e.target)) setMenu(null)
    }
    document.addEventListener('pointerdown', away, true)
    return () => document.removeEventListener('pointerdown', away, true)
  }, [menu])

  // The actions a menu item can start here.
  const start = (item) => {
    setMenu(null)
    if (item.id === 'rename') setRenaming(true)
    else if (item.id === 'delete' && confirm) setConfirming(true)
    else item.onSelect()
  }
  const focusRow = () => requestAnimationFrame(() => li.current?.querySelector('.nav-card, .nav-slim')?.focus())

  const rowProps = {
    onContextMenu: (e) => {
      e.preventDefault()
      openMenu(e.clientX, e.clientY)
    },
    onKeyDown: (e) => {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault()
        moveFocus(e.currentTarget, e.key === 'ArrowDown' ? 1 : -1)
      } else if ((e.key === 'Delete' || e.key === 'Backspace') && (confirm || onDeleteKey)) {
        e.preventDefault()
        if (confirm) setConfirming(true)
        else onDeleteKey()
      } else if (e.key === 'ContextMenu' || (e.key === 'F10' && e.shiftKey)) {
        e.preventDefault()
        openFromButton(e.currentTarget)
      } else if (e.key === 'F2' && rename) {
        e.preventDefault()
        setRenaming(true)
      }
    },
    // A long press (touch) opens the menu; a swipe left shows the quick actions.
    onPointerDown: (e) => {
      if (e.pointerType !== 'touch') return
      const x0 = e.clientX
      const y0 = e.clientY
      const timer = setTimeout(() => {
        press.current = null
        openMenu(x0, y0)
      }, LONG_PRESS_MS)
      press.current = { x0, y0, timer }
    },
    onPointerMove: (e) => {
      const p = press.current
      if (!p) return
      const dx = e.clientX - p.x0
      const dy = e.clientY - p.y0
      if (Math.abs(dx) > 10 || Math.abs(dy) > 10) clearTimeout(p.timer)
      if (dx < -SWIPE_PX && Math.abs(dy) < 30 && swipe.length) {
        press.current = null
        setSwiped(true)
      }
    },
    onPointerUp: () => {
      if (press.current) clearTimeout(press.current.timer)
      press.current = null
    },
    onPointerCancel: () => {
      if (press.current) clearTimeout(press.current.timer)
      press.current = null
    },
  }

  if (renaming && rename) {
    return (
      <li class="nav-li" ref={li}>
        <Rename
          value={rename.value}
          label={label}
          onDone={(name) => {
            setRenaming(false)
            if (name !== null && name !== rename.value) rename.onSave(name)
            focusRow()
          }}
        />
      </li>
    )
  }
  if (confirming && confirm) {
    return (
      <li class="nav-li" ref={li}>
        <Confirm
          text={confirm.text}
          action={confirm.action}
          onCancel={() => {
            setConfirming(false)
            focusRow()
          }}
          onConfirm={() => {
            setConfirming(false)
            confirm.onConfirm()
          }}
        />
      </li>
    )
  }
  return (
    <li class="nav-li nav-actionable" ref={li} data-swiped={swiped ? 'true' : undefined}>
      {children(rowProps)}
      <button type="button" class="nav-more" aria-label={`More for ${label}`} aria-haspopup="menu" aria-expanded={menu ? 'true' : 'false'} onClick={(e) => openFromButton(e.currentTarget)}>
        ⋯
      </button>
      {swiped ? (
        <span class="nav-swipe">
          {swipe.map((a) => (
            <button key={a.id} type="button" class={a.danger ? 'nav-swipe-btn nav-danger' : 'nav-swipe-btn'} onClick={() => (setSwiped(false), start(a))}>
              {a.label}
            </button>
          ))}
        </span>
      ) : null}
      {menu ? (
        <div
          class="nav-menu"
          role="menu"
          aria-label={`${label}: actions`}
          ref={menuEl}
          style={{ left: `${Math.min(menu.x, (globalThis.innerWidth || 800) - 200)}px`, top: `${Math.min(menu.y, (globalThis.innerHeight || 600) - 40 * items.length - 16)}px` }}
          onKeyDown={(e) => {
            const all = [...e.currentTarget.querySelectorAll('[role="menuitem"]')]
            const at = all.indexOf(document.activeElement)
            if (e.key === 'Escape') {
              e.preventDefault()
              e.stopPropagation()
              setMenu(null)
              focusRow()
            } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
              e.preventDefault()
              all[(at + (e.key === 'ArrowDown' ? 1 : -1) + all.length) % all.length]?.focus()
            } else if (e.key === 'Tab') setMenu(null)
          }}
        >
          {items.map((item) => (
            <button key={item.id} type="button" role="menuitem" class={item.danger ? 'nav-menu-item nav-danger' : 'nav-menu-item'} onClick={() => start(item)}>
              {item.label}
            </button>
          ))}
        </div>
      ) : null}
    </li>
  )
}

function Rename({ value, label, onDone }) {
  const [text, setText] = useState(value)
  const input = useRef(null)
  const done = useRef(false)
  useLayoutEffect(() => input.current?.select(), [])
  const finish = (v) => {
    if (done.current) return
    done.current = true
    onDone(v)
  }
  return (
    <div class="nav-rename">
      <input
        ref={input}
        class="nav-rename-input"
        aria-label={`New name for ${label}`}
        value={text}
        maxLength={64}
        onInput={(e) => setText(e.currentTarget.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault()
            finish(text.trim())
          } else if (e.key === 'Escape') {
            e.preventDefault()
            e.stopPropagation()
            finish(null)
          }
        }}
        onBlur={() => finish(text.trim())}
      />
    </div>
  )
}

function Confirm({ text, action, onCancel, onConfirm }) {
  const cancel = useRef(null)
  // Focus as it is drawn: a key pressed at once (Escape) reaches it.
  useLayoutEffect(() => cancel.current?.focus(), [])
  return (
    <div class="nav-confirm" role="alertdialog" aria-label={text} onKeyDown={(e) => e.key === 'Escape' && (e.preventDefault(), e.stopPropagation(), onCancel())}>
      <p class="nav-confirm-text">{text}</p>
      <div class="nav-confirm-actions">
        <button type="button" class="nav-confirm-btn" ref={cancel} onClick={onCancel}>
          Cancel
        </button>
        <button type="button" class="nav-confirm-btn nav-danger" onClick={onConfirm}>
          {action}
        </button>
      </div>
    </div>
  )
}
