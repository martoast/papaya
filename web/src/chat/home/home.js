// Home (HomeView.jsx): the first page the person lands on (Alex,
// 2026-12-10). Pure, unit-tested in Node.
//
// GET /api/chat/home → {at, conductorId, brief: {text, at}|null,
//   needs: [waiting items, ranked by the hub: what holds an agent first],
//   moving: [{chatId, name, state, goal, done, at}],
//   stuck: [{chatId, name, what, doing, at}],
//   done: [{kind, title, chatId, chatName, at}]}
// Every fact is the hub's; only brief is the Conductor's words.

import { cleanItems, waitingAge } from '../waiting/waiting.js'

export { waitingAge as homeAge }

const str = (v) => (typeof v === 'string' ? v : '')
const num = (v) => (Number.isFinite(v) ? v : 0)

/** "Good morning" / "Good afternoon" / "Good evening" / "Still up?" by the local hour. */
export function greeting(date = new Date()) {
  const h = date.getHours()
  if (h < 5) return 'Still up'
  if (h < 12) return 'Good morning'
  if (h < 18) return 'Good afternoon'
  return 'Good evening'
}

/** The page kept well-formed; anything malformed dropped. */
export function cleanHome(v) {
  const list = (a) => (Array.isArray(a) ? a : [])
  const brief = v?.brief && str(v.brief.text).trim() ? { text: str(v.brief.text).trim(), at: num(v.brief.at) } : null
  return {
    at: num(v?.at),
    conductorId: str(v?.conductorId),
    brief,
    // The hub's order (its rank) is kept: cleanItems does not sort.
    needs: cleanItems(v?.needs),
    moving: list(v?.moving)
      .filter((c) => str(c?.chatId))
      .map((c) => ({ chatId: c.chatId, name: str(c.name) || 'A chat', state: str(c.state), goal: str(c.goal), done: str(c.done), at: num(c.at) })),
    stuck: list(v?.stuck)
      .filter((s) => str(s?.chatId) && str(s?.what))
      .map((s) => ({ chatId: s.chatId, name: str(s.name) || 'A chat', what: str(s.what), doing: str(s.doing), at: num(s.at) })),
    done: list(v?.done)
      .filter((d) => str(d?.title))
      .map((d) => ({ kind: str(d.kind), title: str(d.title), chatId: str(d.chatId), chatName: str(d.chatName), at: num(d.at) })),
  }
}

const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`

/**
 * One line of facts under the greeting: what needs the person, what is
 * moving, what is stuck, what got done ("2 things need you · 3 chats
 * moving · 1 stuck · 4 done today"); "Nothing needs you right now." when
 * all is quiet.
 */
export function factsLine(home) {
  const parts = []
  if (home.needs.length) parts.push(`${plural(home.needs.length, 'thing needs', 'things need')} you`)
  if (home.moving.length) parts.push(`${plural(home.moving.length, 'chat', 'chats')} moving`)
  if (home.stuck.length) parts.push(`${home.stuck.length} stuck`)
  if (home.done.length) parts.push(`${home.done.length} done today`)
  if (!home.needs.length && !parts.length) return 'Nothing needs you right now.'
  if (!home.needs.length) parts.unshift('Nothing needs you')
  return parts.join(' · ')
}

/** The chats whose request cards Home shows (answered on Home). */
export function requestThreads(home) {
  return home.needs.filter((it) => (it.kind === 'approval' || it.kind === 'question') && it.chatId).map((it) => it.chatId)
}

/** The words for a moving chat's state. */
export function movingWords(c) {
  if (c.state === 'working') return 'working'
  if (c.state === 'needs-you') return 'waiting on you'
  return 'idle'
}

/** An error the view can show as it is. */
export class HomeError extends Error {
  constructor(status, message) {
    super(message)
    this.status = status
  }
}

/** The hub's Home route. */
export function createHomeApi(fetchImpl = (...a) => globalThis.fetch(...a)) {
  return {
    async load() {
      let res
      try {
        res = await fetchImpl('/api/chat/home', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
      } catch {
        throw new HomeError(0, 'Papaya could not be reached.')
      }
      if (!res.ok) {
        throw new HomeError(res.status, res.status === 401 || res.status === 403 ? 'Papaya did not let this page load Home. Sign in again.' : `Papaya could not load Home (${res.status}).`)
      }
      let data = null
      try {
        data = await res.json()
      } catch {
        throw new HomeError(0, 'Home came back unreadable.')
      }
      return cleanHome(data)
    },
  }
}
