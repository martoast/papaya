// The Conductor's activity feed (ActivityView.jsx): what Papaya's watcher
// noticed and what the Conductor did, recorded by the hub
// (internal/httpapi/chat_activity.go). Pure, unit-tested in Node.
//
// GET /api/chat/conductor/activity?before=<id>&limit=<n> →
// {entries: [{id, at, kind, chatId?, chatName?, text}], more}, newest first.
// A new line is announced on /api/events as {type: 'conductor.activity'};
// themes.js passes it on to this page as ACTIVITY_EVENT.

/** The window event a new line of the feed raises. */
export const ACTIVITY_EVENT = 'papaya:conductor-activity'

/** How many lines a page asks for. */
export const ACTIVITY_PAGE = 50

const KINDS = {
  noticed: { word: 'Noticed', tone: 'noticed' },
  acted: { word: 'Acted', tone: 'acted' },
  pinged: { word: 'Pinged you', tone: 'pinged' },
  corrected: { word: 'Corrected', tone: 'noticed' },
  repeat: { word: 'Repeated mistake', tone: 'pinged' },
  asked: { word: 'Asked you', tone: 'pinged' },
  'goal-met': { word: 'Goal met', tone: 'acted' },
}

/** The word and tone of a line's kind; an unknown kind shows as itself. */
export function activityKind(kind) {
  return KINDS[kind] ?? { word: String(kind || 'Activity'), tone: 'other' }
}

const pad = (n) => String(n).padStart(2, '0')
const DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']

/**
 * When a line happened, short: "14:05" today, "Yesterday 14:05",
 * "Mon 14:05" this week, "Dec 3 14:05" before. In the page's own zone.
 */
export function activityTime(at, now = Date.now()) {
  const d = new Date(at)
  if (!Number.isFinite(d.getTime())) return ''
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  const day = (x) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime()
  const n = new Date(now)
  const days = Math.round((day(n) - day(d)) / 86_400_000)
  if (days <= 0) return hm
  if (days === 1) return `Yesterday ${hm}`
  if (days < 7) return `${DAYS[d.getDay()]} ${hm}`
  return `${MONTHS[d.getMonth()]} ${d.getDate()} ${hm}`
}

/** Lines kept well-formed: an id, a time, words; anything else dropped. */
export function cleanEntries(list) {
  if (!Array.isArray(list)) return []
  return list
    .filter((e) => e && Number.isFinite(e.id) && Number.isFinite(e.at))
    .map((e) => ({
      id: e.id,
      at: e.at,
      kind: typeof e.kind === 'string' ? e.kind : '',
      chatId: typeof e.chatId === 'string' ? e.chatId : '',
      chatName: typeof e.chatName === 'string' ? e.chatName : '',
      text: typeof e.text === 'string' ? e.text : '',
    }))
}

/** Two lists of lines as one, each line once, newest first. */
export function mergeEntries(a = [], b = []) {
  const byId = new Map()
  for (const e of [...a, ...b]) byId.set(e.id, e)
  return [...byId.values()].sort((x, y) => y.id - x.id)
}

/** The oldest id shown: where the next page starts. */
export function oldestId(entries) {
  return entries.length ? entries[entries.length - 1].id : 0
}

/** The hub's activity route. */
export function createActivityApi(fetchImpl = (...a) => globalThis.fetch(...a)) {
  return {
    /** One page, newest first: {entries, more}. Throws Error with words. */
    async page({ before = 0, limit = ACTIVITY_PAGE } = {}) {
      const q = new URLSearchParams({ limit: String(limit) })
      if (before > 0) q.set('before', String(before))
      let res
      try {
        res = await fetchImpl(`/api/chat/conductor/activity?${q}`, { credentials: 'same-origin', headers: { Accept: 'application/json' } })
      } catch {
        throw new Error('Papaya could not be reached.')
      }
      if (!res.ok) throw new Error(`Could not load the activity (${res.status}).`)
      let data = null
      try {
        data = await res.json()
      } catch {
        data = null
      }
      return { entries: cleanEntries(data?.entries), more: data?.more === true }
    },
  }
}
