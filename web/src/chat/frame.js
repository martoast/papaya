// The page's frame with chat on (docs/chat/17-layout.md 17.1): the sidebar
// beside the main area, no tab strip.
// - The sidebar is 256 px by default, resizable from 208 px to the window
//   less 640 px by its rail (a 16 px hit area on its right edge; a double
//   click resets it); width and open state are saved in this browser.
// - Collapsed, it is gone: a 28 px toggle stays at the top left and a
//   16 x 64 px handle near the left edge brings it back. Ctrl/Cmd+B toggles
//   it (not while a terminal has the keyboard: Ctrl+B belongs to tmux there).
//   Dragging it below three quarters of its minimum collapses it.
// - Below 768 px it is the home screen, a sheet 100vw - 12px wide; a chat or
//   terminal opens over the whole screen with a way back (data-view).

export const SIDE_DEFAULT = 256
export const SIDE_MIN = 208
export const MAIN_MIN = 640
export const MOBILE_MAX = 767
const COLLAPSE_RATIO = 0.75
const WIDTH_KEY = 'papaya.side.width'
const OPEN_KEY = 'papaya.side.open'

/** A sidebar width kept within its limits for a window this wide. */
export const RAIL_W = 72
export const clampSide = (w, windowWidth) => Math.round(Math.max(SIDE_MIN, Math.min(Number.isFinite(w) ? w : SIDE_DEFAULT, Math.max(SIDE_MIN, windowWidth - MAIN_MIN - RAIL_W))))

function read(storage, key) {
  try {
    return storage?.getItem(key) ?? null
  } catch {
    return null
  }
}
function write(storage, key, value) {
  try {
    storage?.setItem(key, value)
  } catch {
    // kept for this page only
  }
}

/**
 * Builds the frame into the page's surface (#surface, around #stack).
 * @param {{surface: HTMLElement, body?: HTMLElement, storage?: Storage, win?: Window}} o
 * @returns {{side: HTMLElement, toggle: () => void, setOpen: (open: boolean) => void, isOpen: () => boolean}}
 */
export function createFrame({ surface, body = document.body, storage = globalThis.localStorage, win = globalThis }) {
  const side = document.createElement('aside')
  side.id = 'side'
  side.className = 'side'
  const content = document.createElement('div')
  content.className = 'side-content'
  const rail = document.createElement('div')
  rail.className = 'side-rail'
  rail.setAttribute('role', 'separator')
  rail.setAttribute('aria-orientation', 'vertical')
  rail.setAttribute('aria-label', 'Resize the sidebar')
  rail.title = 'Drag to resize, double-click to reset'
  side.append(content, rail)
  surface.prepend(side)
  // The app's places (appNav.js; Alex, 2026-12-11): a slim column left of
  // the sidebar, always there on a desktop. The sidebar beside it is the
  // list of the place shown (Chats, Terminals), else it is not shown
  // (data-list).
  const nav = document.createElement('nav')
  nav.id = 'rail'
  nav.className = 'app-rail'
  nav.setAttribute('aria-label', 'Places')
  surface.prepend(nav)

  // Shown only while the sidebar is collapsed.
  const reopen = document.createElement('button')
  reopen.type = 'button'
  reopen.className = 'side-reopen'
  reopen.setAttribute('aria-label', 'Show the sidebar')
  reopen.title = 'Show the sidebar (Ctrl+B)'
  reopen.textContent = '▸'
  const edge = document.createElement('button')
  edge.type = 'button'
  edge.className = 'side-edge'
  edge.setAttribute('aria-label', 'Show the sidebar')
  surface.append(reopen, edge)

  const saved = read(storage, WIDTH_KEY)
  let width = clampSide(saved === null ? SIDE_DEFAULT : Number(saved), win.innerWidth)
  let open = read(storage, OPEN_KEY) !== '0'
  const apply = () => {
    body.style.setProperty('--side-w', `${width}px`)
    body.dataset.side = open ? 'open' : 'closed'
    win.dispatchEvent(new Event('resize')) // the terminals refit to the new main width
  }
  const setOpen = (next) => {
    open = next
    write(storage, OPEN_KEY, open ? '1' : '0')
    apply()
  }
  const toggle = () => setOpen(!open)
  apply()

  rail.addEventListener('dblclick', () => {
    width = SIDE_DEFAULT
    write(storage, WIDTH_KEY, String(width))
    apply()
  })
  rail.addEventListener('pointerdown', (e) => {
    e.preventDefault()
    rail.setPointerCapture?.(e.pointerId)
    body.dataset.resizing = 'true'
    const move = (ev) => {
      const w = ev.clientX - side.getBoundingClientRect().left
      if (w < SIDE_MIN * COLLAPSE_RATIO) {
        end()
        setOpen(false)
        return
      }
      width = clampSide(w, win.innerWidth)
      body.style.setProperty('--side-w', `${width}px`)
    }
    const end = () => {
      rail.removeEventListener('pointermove', move)
      rail.removeEventListener('pointerup', end)
      rail.removeEventListener('pointercancel', end)
      delete body.dataset.resizing
      write(storage, WIDTH_KEY, String(width))
      apply()
    }
    rail.addEventListener('pointermove', move)
    rail.addEventListener('pointerup', end)
    rail.addEventListener('pointercancel', end)
  })
  reopen.addEventListener('click', () => setOpen(true))
  edge.addEventListener('click', () => setOpen(true))
  win.addEventListener('resize', () => {
    const w = clampSide(width, win.innerWidth)
    if (w !== width) {
      width = w
      body.style.setProperty('--side-w', `${width}px`)
    }
  })
  win.document?.addEventListener('keydown', (e) => {
    if (!(e.ctrlKey || e.metaKey) || e.shiftKey || e.altKey || e.key.toLowerCase() !== 'b') return
    // A terminal keeps Ctrl+B (tmux's prefix).
    if (e.target?.closest?.('.term-host')) return
    e.preventDefault()
    toggle()
  })
  return { side: content, rail: nav, toggle, setOpen, isOpen: () => open }
}
