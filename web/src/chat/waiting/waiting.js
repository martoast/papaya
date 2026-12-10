// "Waiting on you" (WaitingView.jsx): one list of every open decision across
// the person's chats, cleared in one place. Pure, unit-tested in Node.
//
// GET  /api/chat/waiting → {items: [{id, kind, chatId, chatName, title,
//      context, options: [{label}], at}]}, the caller's own, newest first.
//      kind: approval (an approval card waits), question (a question card
//      waits), asked (an agent ended its turn asking in plain words),
//      decision (the Conductor put something to the person, with options).
// POST /api/chat/waiting/{id}/answer {option?, text?} → 204 (decision only:
//      the hub passes it to the Conductor as the person's own message).
// POST /api/chat/waiting/{id}/dismiss → 204 (decision only: drops it).
// A change is announced on /api/events as {type: 'waiting'}; themes.js
// passes it on to this page as WAITING_EVENT.

/** The window event a possible change of the list raises. */
export const WAITING_EVENT = 'papaya:waiting'

/** Context longer than this starts folded. */
export const LONG_CONTEXT = 280

/** The most words a free-text answer may carry. */
export const MAX_ANSWER = 2000

const KINDS = {
  approval: { word: 'Approval', tone: 'approval' },
  question: { word: 'Question', tone: 'question' },
  asked: { word: 'Asked you', tone: 'asked' },
  decision: { word: 'Decision', tone: 'decision' },
}

/** The word and tone of an item's kind; an unknown kind shows as itself. */
export function waitingKind(kind) {
  return KINDS[kind] ?? { word: String(kind || 'Waiting'), tone: 'other' }
}

/** Whether the item is answered here (a decision) or on its card in the chat. */
export function answersHere(item) {
  return item?.kind === 'decision'
}

const str = (v) => (typeof v === 'string' ? v : '')

/** Items kept well-formed: an id and a time, strings where strings belong; anything else dropped. */
export function cleanItems(list) {
  if (!Array.isArray(list)) return []
  const seen = new Set()
  const out = []
  for (const it of list) {
    if (!it || typeof it.id !== 'string' || !it.id || !Number.isFinite(it.at) || seen.has(it.id)) continue
    seen.add(it.id)
    out.push({
      id: it.id,
      kind: str(it.kind),
      chatId: str(it.chatId),
      chatName: str(it.chatName),
      title: str(it.title),
      context: str(it.context),
      options: Array.isArray(it.options) ? it.options.map((o) => str(o?.label).trim()).filter(Boolean).map((label) => ({ label })) : [],
      at: it.at,
    })
  }
  return out
}

/** Newest first; equal times by id, so the order never jumps between fetches. */
export function sortItems(items) {
  return [...items].sort((a, b) => b.at - a.at || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
}

/** How many items wait. */
export function waitingCount(items) {
  return Array.isArray(items) ? items.length : 0
}

/** The list without one item (answered or dismissed here, before the hub says so). */
export function withoutItem(items, id) {
  return items.filter((it) => it.id !== id)
}

/** How long an item has waited, short: "just now", "5m", "2h", "3d", "Dec 3". */
export function waitingAge(at, now = Date.now()) {
  if (!Number.isFinite(at)) return ''
  const s = Math.max(0, Math.floor((now - at) / 1000))
  if (s < 60) return 'just now'
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h}h`
  const d = Math.floor(h / 24)
  if (d < 7) return `${d}d`
  const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']
  const date = new Date(at)
  return `${MONTHS[date.getMonth()]} ${date.getDate()}`
}

/** Whether the context is long enough to start folded. */
export function isLong(context, limit = LONG_CONTEXT) {
  return str(context).length > limit || str(context).split('\n').length > 5
}

/** The folded context: the start, cut at a word, with an ellipsis. */
export function foldContext(context, limit = LONG_CONTEXT) {
  const c = str(context)
  const lines = c.split('\n')
  let head = lines.length > 5 ? lines.slice(0, 5).join('\n') : c
  if (head.length > limit) {
    head = head.slice(0, limit)
    const sp = head.lastIndexOf(' ')
    if (sp > limit * 0.6) head = head.slice(0, sp)
  }
  return head.length < c.length ? `${head.trimEnd()}…` : c
}

/**
 * The body of an answer: an option's label, or the person's own words
 * (trimmed, at most MAX_ANSWER); null when there is nothing to send.
 */
export function answerBody({ option = '', text = '' } = {}) {
  const o = str(option).trim()
  if (o) return { option: o }
  const t = str(text).trim()
  if (t) return { text: t.slice(0, MAX_ANSWER) }
  return null
}

/** An error the view can show as it is. */
export class WaitingError extends Error {
  constructor(status, message) {
    super(message)
    this.status = status
  }
}

function refusal(status, what) {
  if (status === 404) return 'That is no longer waiting.'
  if (status === 409) return 'That one is answered in its chat.'
  if (status === 401 || status === 403) return 'Papaya did not let this page do that. Sign in again.'
  if (status >= 500) return `Papaya could not ${what} now (${status}).`
  return `Could not ${what} (${status}).`
}

async function call(fetchImpl, method, url, body, what) {
  let res
  try {
    res = await fetchImpl(url, {
      method,
      credentials: 'same-origin',
      headers: body ? { 'Content-Type': 'application/json', Accept: 'application/json' } : { Accept: 'application/json' },
      ...(body ? { body: JSON.stringify(body) } : {}),
    })
  } catch {
    throw new WaitingError(0, 'Papaya could not be reached.')
  }
  if (!res.ok) {
    let data = null
    try {
      data = await res.json()
    } catch {
      data = null
    }
    const words = typeof data?.error === 'string' && data.error && res.status < 500 && res.status !== 404 ? data.error : refusal(res.status, what)
    throw new WaitingError(res.status, words)
  }
  if (res.status === 204) return null
  try {
    return await res.json()
  } catch {
    return null
  }
}

/** The hub's waiting routes. Each rejects with a WaitingError that has words. */
export function createWaitingApi(fetchImpl = (...a) => globalThis.fetch(...a)) {
  const path = (id, verb) => `/api/chat/waiting/${encodeURIComponent(id)}/${verb}`
  return {
    /** Everything waiting, newest first. */
    async list() {
      const data = await call(fetchImpl, 'GET', '/api/chat/waiting', null, 'load what is waiting')
      return sortItems(cleanItems(data?.items))
    },
    /** Answers a decision with an option's label or words. */
    async answer(id, answer) {
      const body = answerBody(answer)
      if (!body) throw new WaitingError(0, 'Pick an option or write an answer.')
      await call(fetchImpl, 'POST', path(id, 'answer'), body, 'send the answer')
    },
    /** Drops a decision. */
    async dismiss(id) {
      await call(fetchImpl, 'POST', path(id, 'dismiss'), null, 'dismiss it')
    },
  }
}
