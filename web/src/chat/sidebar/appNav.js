// The app's navigation (Alex, 2026-12-11): one list of places, the same on
// the desktop's sidebar and the phone's menu. Home, Conductor, Chats,
// Terminals, Machines, Accounts, Team, Settings.
//
// Kinds:
//   page  – shown in the main area (desktop) or as a phone screen, with its
//           own address, so a reload comes back to it;
//   chat  – the Conductor: opens its chat;
//   panel – Machines, Accounts and Team: their own panels (for now).
//
// The phone's bottom bar is short (Alex: "a small bottom bar"): Home, Chats,
// the Conductor, and a Menu that holds every place.

export const PLACES = [
  { id: 'home', label: 'Home', kind: 'page', path: '/' },
  { id: 'conductor', label: 'Conductor', kind: 'chat' },
  { id: 'chats', label: 'Chats', kind: 'page', path: '/chats' },
  { id: 'terminals', label: 'Terminals', kind: 'page', path: '/terminals' },
  { id: 'machines', label: 'Machines', kind: 'panel', menu: 'settings' },
  { id: 'accounts', label: 'Accounts', kind: 'panel', menu: 'accounts' },
  { id: 'team', label: 'Team', kind: 'panel', menu: 'team' },
  { id: 'settings', label: 'Settings', kind: 'page', path: '/settings' },
]

/** The pages (they have an address). */
export const PAGES = PLACES.filter((p) => p.kind === 'page').map((p) => p.id)

/** The page an address shows; '' when it is not one of the app's (the caller keeps its default). */
export function pageOfPath(pathname) {
  const p = String(pathname || '/').replace(/\/+$/, '') || '/'
  if (p === '/home') return 'home'
  return PLACES.find((x) => x.kind === 'page' && x.path === p)?.id ?? ''
}

/** A page's address. */
export function pathOfPage(id) {
  return PLACES.find((x) => x.id === id && x.kind === 'page')?.path ?? '/'
}

/**
 * The places this person sees, in order, from what the page offers:
 *   menu: the page's controls (sideMenu: settings = Machines, accounts, team,
 *         each with hidden and dot); a panel shows only when its control does.
 *   conductor: whether there is a Conductor to open.
 *   home: whether this page has Home.
 * Each place: {id, label, kind, path?, dot?, onSelect?} (onSelect: a panel's).
 */
export function places({ menu = [], conductor = true, home = true } = {}) {
  const byId = new Map(menu.map((m) => [m.id, m]))
  const out = []
  for (const p of PLACES) {
    if (p.id === 'home' && !home) continue
    if (p.id === 'conductor' && !conductor) continue
    if (p.kind === 'panel') {
      const m = byId.get(p.menu)
      if (!m || m.hidden) continue
      out.push({ ...p, onSelect: m.onSelect, dot: !!m.dot })
      continue
    }
    if (p.id === 'settings') {
      // Settings carries the dot of what it holds (an update waiting).
      const dot = menu.some((m) => !m.hidden && m.dot && !PLACES.some((x) => x.menu === m.id))
      out.push({ ...p, dot })
      continue
    }
    out.push({ ...p })
  }
  return out
}

/** What Settings holds: the page's controls that are not places of their own. */
export function settingsItems(menu = []) {
  return menu.filter((m) => !m.hidden && !PLACES.some((x) => x.menu === m.id))
}

/** The phone's bottom bar: Home, Chats, the Conductor, and the Menu. */
export function phoneBar(list) {
  return ['home', 'chats', 'conductor'].map((id) => list.find((p) => p.id === id)).filter(Boolean)
}
