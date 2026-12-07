// The "update available" notice (internal/update, GET /api/update): the
// admin's sidebar gets an "Update Papaya" item when a newer release is out;
// it opens a sheet with the one command that upgrades this install where it
// runs (Docker or a service; it rolls back by itself if the new version does
// not come up). Nothing is run from the page: a container cannot replace
// itself. Values from the hub are set as text, never as HTML.

let status = null
let onChange = () => {}

/** The latest answer, or null before the first one. */
export function updateStatus() {
  return status
}

async function load() {
  try {
    const res = await fetch('/api/update', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
    if (!res.ok) return // a team member (403) or an older hub: no notice
    const next = await res.json()
    const was = status?.available && status?.latest
    status = next
    if ((status?.available && status?.latest) !== was) onChange(status)
  } catch {
    // offline: try again at the next look
  }
}

/** Looks now and every six hours; changed is told when the answer changes. */
export function watchUpdates(changed = () => {}) {
  onChange = changed
  load()
  setInterval(load, 6 * 60 * 60 * 1000)
}

function node(tag, cls, text) {
  const n = document.createElement(tag)
  if (cls) n.className = cls
  if (text != null) n.textContent = text
  return n
}

/** Opens the sheet with the command (and a Copy button). */
export function showUpdate(s = status, copy = (t) => navigator.clipboard?.writeText(t)) {
  if (!s?.available || document.getElementById('update-sheet')) return
  const sheet = node('div')
  sheet.id = 'update-sheet'
  sheet.setAttribute('role', 'dialog')
  sheet.setAttribute('aria-label', 'Update Papaya')
  const card = node('div', 'up-card')
  const close = node('button', 'up-close', '×')
  close.type = 'button'
  close.setAttribute('aria-label', 'Close')
  const head = node('div', 'up-head')
  head.append(node('b', '', `Papaya ${s.latest} is out`), node('span', '', `This one runs ${s.current}.`))
  const how = node('p', 'up-how', 'Run this on the machine Papaya runs on. It keeps your settings and chats, and puts the old version back by itself if the new one does not start.')
  const row = node('div', 'up-row')
  const cmd = node('code', 'up-cmd', s.command)
  const btn = node('button', 'up-copy', 'Copy')
  btn.type = 'button'
  btn.addEventListener('click', async () => {
    try {
      await copy(s.command)
      btn.textContent = 'Copied'
    } catch {
      btn.textContent = 'Select and copy'
    }
  })
  row.append(cmd, btn)
  card.append(close, head, how, row)
  if (s.url && /^https:\/\/github\.com\//.test(s.url)) {
    const a = node('a', 'up-notes', "What's new")
    a.href = s.url
    a.target = '_blank'
    a.rel = 'noopener noreferrer'
    card.append(a)
  }
  sheet.append(card)
  const shut = () => sheet.remove()
  close.addEventListener('click', shut)
  sheet.addEventListener('click', (e) => {
    if (e.target === sheet) shut()
  })
  sheet.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') shut()
  })
  document.body.appendChild(sheet)
  btn.focus()
}
