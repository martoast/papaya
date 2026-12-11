// The app's navigation (Alex, 2026-12-11): one list of places, the same on
// the desktop's rail and the phone's menu: Home, Conductor, Chats, Terminals,
// Settings. Machines, Accounts and Team are in Settings (Alex: the nav was
// overloaded, and they make more sense there).
//
// Kinds:
//   page  – shown in the main area (desktop) or as a phone screen, with its
//           own address, so a reload comes back to it;
//   chat  – the Conductor: opens its chat.
//
// The phone's bottom bar is short (Alex: "a small bottom bar"): Home, Chats,
// the Conductor, and a Menu that holds every place.

export const PLACES = [
  { id: 'home', label: 'Home', kind: 'page', path: '/' },
  { id: 'conductor', label: 'Conductor', kind: 'chat' },
  { id: 'chats', label: 'Chats', kind: 'page', path: '/chats' },
  { id: 'terminals', label: 'Terminals', kind: 'page', path: '/terminals' },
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
 * The places this person sees, in order:
 *   menu: the page's controls (sideMenu), each with hidden and dot; Settings
 *         holds them and carries their dot (new machines, an update).
 *   conductor: whether there is a Conductor to open.
 *   home: whether this page has Home.
 * Each place: {id, label, kind, path?, dot?}.
 */
export function places({ menu = [], conductor = true, home = true } = {}) {
  const out = []
  for (const p of PLACES) {
    if (p.id === 'home' && !home) continue
    if (p.id === 'conductor' && !conductor) continue
    if (p.id === 'settings') {
      out.push({ ...p, dot: menu.some((m) => !m.hidden && m.dot) })
      continue
    }
    out.push({ ...p })
  }
  return out
}

/** What Settings holds: the page's controls (Machines, Accounts, Team, Appearance, …) this person has. */
export function settingsItems(menu = []) {
  return menu.filter((m) => !m.hidden)
}

/** The phone's bottom bar: Home, Chats, the Conductor, and the Menu. */
export function phoneBar(list) {
  return ['home', 'chats', 'conductor'].map((id) => list.find((p) => p.id === id)).filter(Boolean)
}
