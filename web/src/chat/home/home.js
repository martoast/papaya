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
  // Only the Conductor's own brief is shown (the hub sends no other).
  const brief = v?.brief && v.brief.by === 'conductor' && str(v.brief.text).trim() ? { text: str(v.brief.text).trim(), at: num(v.brief.at) } : null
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

/** How many cards Home shows before "Show all". */
export const NEEDS_SHOWN = 6

/** The needs Home renders now: the first NEEDS_SHOWN, or all once asked. */
export function visibleNeeds(needs, showAll, limit = NEEDS_SHOWN) {
  return showAll ? needs : needs.slice(0, limit)
}

const isRequest = (it) => (it.kind === 'approval' || it.kind === 'question') && !!it.chatId && it.id.startsWith('request:')

/** The request id a need names ("request:<id>"), or ''. */
export const requestIdOf = (it) => (isRequest(it) ? it.id.slice('request:'.length) : '')

/** The chats to keep loaded: those of the request cards Home renders now. */
export function heldThreads(shown) {
  return [...new Set(shown.filter(isRequest).map((it) => it.chatId))]
}

/**
 * The requests Home shows live (answerable on Home): of the cards it renders
 * now, each approval or question whose chat's pending request, as the store
 * has it, is that very request. A card further down, or a chat whose pending
 * request is another one, is not (Sol on home-8e83be0, 1).
 */
export function liveRequests(shown, pendingOf) {
  const out = []
  for (const it of shown) {
    const id = requestIdOf(it)
    if (id && pendingOf(it.chatId)?.id === id && pendingOf(it.chatId)?.status === 'pending') out.push(id)
  }
  return out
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

/**
 * Home without anything about a chat the person no longer has (the shell
 * dropped it: deleted, or its machine taken away): applied at once, before
 * the next load says the rest (Sol on home-d6c84a4, 1). known(id) says
 * whether the shell still lists that chat.
 */
export function pruneHome(home, known) {
  if (!home) return home
  const keep = (id) => !id || known(id)
  const out = {
    ...home,
    conductorId: home.conductorId && known(home.conductorId) ? home.conductorId : '',
    needs: home.needs.filter((x) => keep(x.chatId)),
    moving: home.moving.filter((x) => known(x.chatId)),
    stuck: home.stuck.filter((x) => known(x.chatId)),
    done: home.done.filter((x) => keep(x.chatId)),
  }
  const same = out.conductorId === home.conductorId && ['needs', 'moving', 'stuck', 'done'].every((k) => out[k].length === home[k].length)
  return same ? home : out
}

/** Whether "Ask the Conductor" may send now: never while an earlier send's outcome is unknown. */
export function askMaySend(state, text) {
  return !!String(text ?? '').trim() && state !== 'sending' && state !== 'unsure'
}
