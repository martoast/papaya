// Shared chats across linked Papayas (Alex, 2026-12-19: "like Google
// Drive": share one of his chats or projects with Vel, who has her own
// Papaya). Two sides, one web app:
//
// - The owner shares a chat or a project with a person on a linked Papaya,
//   as a Viewer (sees it live) or a Collaborator (also messages the agent
//   and stops it; approvals stay the owner's):
//     GET /api/shares?threadId=|projectId=   POST /api/shares   DELETE /api/shares/{id}
// - The person it is shared with sees it on their own Papaya, under
//   "Shared with me", fetched through their hub from the owner's:
//     GET  /api/shared
//     GET  /api/shared/{link}/{id}/items?since=<ms>
//     POST /api/shared/{link}/{id}/messages {text, clientId}
//     POST /api/shared/{link}/{id}/interrupt
//     GET  /api/shared/{link}/{id}/media/{mid}
//
// The pure parts (cleaning, merging items, rewriting media addresses,
// labels) live here, with the fetches; SharedUI.jsx draws them.
import { agentName } from '../timeline/agentWords.js'

export const SHARED_EVENT = 'papaya:shared'
export const ROLES = ['viewer', 'collaborator']
export const ROLE_WORDS = {
  viewer: { label: 'Viewer', hint: 'Sees the chat live.' },
  collaborator: { label: 'Collaborator', hint: 'Can also message the agent and stop it. Approvals stay yours.' },
}
export const POLL_ITEMS_MS = 2000
export const POLL_LIST_MS = 20000

const str = (v) => (typeof v === 'string' ? v : '')
const num = (v) => (Number.isFinite(v) ? v : 0)

async function call(fetchImpl, method, path, body) {
  let res
  try {
    res = await fetchImpl(path, {
      method,
      credentials: 'same-origin',
      headers: { Accept: 'application/json', ...(body ? { 'Content-Type': 'application/json' } : {}) },
      ...(body ? { body: JSON.stringify(body) } : {}),
    })
  } catch {
    throw { status: 0, words: 'Papaya could not be reached.' }
  }
  let data = null
  if (res.status !== 204) {
    try {
      data = await res.json()
    } catch {
      data = null
    }
  }
  if (!res.ok) {
    const said = typeof data?.error === 'string' && data.error ? data.error : ''
    throw { status: res.status, words: said || (res.status === 404 ? 'That is no longer shared.' : res.status === 403 ? 'Not allowed.' : `Refused (${res.status}).`) }
  }
  return data
}

const enc = encodeURIComponent

// ----------------------------------------------------------------- owner side

/** A role as known, else viewer (the least). */
export const cleanRole = (r) => (ROLES.includes(r) ? r : 'viewer')

/** Shares as the hub sent them, well-formed, newest first. */
export function cleanShares(list) {
  if (!Array.isArray(list)) return []
  const seen = new Set()
  const out = []
  for (const s of list) {
    const id = str(s?.id)
    if (!id || seen.has(id)) continue
    seen.add(id)
    out.push({ id, kind: s.kind === 'project' ? 'project' : 'thread', targetId: str(s.targetId), linkId: str(s.linkId), linkLabel: str(s.linkLabel), login: str(s.login), role: cleanRole(s.role), createdAt: num(s.createdAt) })
  }
  return out.sort((a, b) => b.createdAt - a.createdAt || (a.id < b.id ? -1 : 1))
}

/** The shares of a chat ({threadId}) or a project ({projectId}). */
export async function listShares({ threadId = '', projectId = '' }, fetchImpl = globalThis.fetch) {
  const q = projectId ? `projectId=${enc(projectId)}` : `threadId=${enc(threadId)}`
  try {
    return cleanShares(await call(fetchImpl, 'GET', `/api/shares?${q}`))
  } catch (err) {
    if (err?.status === 404) return []
    throw err
  }
}

export async function addShare({ kind, targetId, linkId, login, role, allowSeat }, fetchImpl = globalThis.fetch) {
  const body = { kind: kind === 'project' ? 'project' : 'thread', targetId, linkId: wireLinkId(linkId), login: str(login).trim(), role: cleanRole(role) }
  // A teammate collaborator may answer on their own account here (P1): on unless turned off.
  if (typeof allowSeat === 'boolean' && body.linkId === 'local' && body.role === 'collaborator') body.allowSeat = allowSeat
  const s = await call(fetchImpl, 'POST', '/api/shares', body)
  return cleanShares([s])[0] ?? null
}

export async function removeShare(id, fetchImpl = globalThis.fetch) {
  await call(fetchImpl, 'DELETE', `/api/shares/${enc(id)}`)
}

/**
 * Where a chat can be shared to now: each person on this Papaya's team
 * (id "local:<login>", sent as linkId "local"), then the active linked
 * Papayas. A person who may see neither gets none.
 */
export async function activeLinks(fetchImpl = globalThis.fetch) {
  const team = await call(fetchImpl, 'GET', '/api/team').catch(() => null)
  const members = Array.isArray(team?.members) ? team.members : []
  const out = members.filter((m) => str(m?.login)).map((m) => ({ id: `local:${str(m.login)}`, label: `${str(m.login)} (on your Papaya)`, owner: str(m.login) }))
  let data
  try {
    data = await call(fetchImpl, 'GET', '/api/federation/links')
  } catch (err) {
    if (err?.status === 403 || err?.status === 404) return out
    throw err
  }
  const links = Array.isArray(data?.links) ? data.links : []
  return out.concat(links.filter((l) => l?.status === 'active' && str(l.id)).map((l) => ({ id: str(l.id), label: str(l.label) || str(l.url), owner: str(l.owner) })))
}

/** The linkId a choice is sent as: "local" for a person on this Papaya. */
export function wireLinkId(id) {
  return str(id).startsWith('local:') ? 'local' : str(id)
}

/** What's wrong with a new share, in words; '' when it can be sent. */
export function shareProblem({ linkId, login, role }) {
  if (!str(linkId)) return 'Pick who to share it with.'
  const l = str(login).trim()
  if (!l) return 'Say whose login on that Papaya.'
  if (l.length > 200 || /\s/.test(l)) return 'That does not look like a login.'
  if (!ROLES.includes(role)) return 'Pick Viewer or Collaborator.'
  return ''
}

/** One share as a line: "vel@… on Vel's Papaya · Collaborator". */
export function shareLine(s) {
  return `${s.login}${s.linkLabel ? ` on ${s.linkLabel}` : ''} · ${ROLE_WORDS[s.role]?.label ?? 'Viewer'}`
}

// ---------------------------------------------------------------- receiver side

/** A shared chat's key in this page: link and id. */
export const sharedKey = (c) => `${str(c?.link)}/${str(c?.id)}`

/** The chats shared with this person, well-formed, newest first. */
export function cleanShared(list) {
  if (!Array.isArray(list)) return []
  const seen = new Set()
  const out = []
  for (const c of list) {
    const link = str(c?.link)
    const id = str(c?.id)
    if (!link || !id || seen.has(`${link}/${id}`)) continue
    seen.add(`${link}/${id}`)
    out.push({
      link,
      linkLabel: str(c.linkLabel) || link,
      id,
      name: str(c.name),
      title: str(c.title),
      owner: str(c.owner),
      agent: str(c.agent),
      model: str(c.model),
      machine: str(c.machine),
      status: str(c.status) || 'idle',
      lastLine: str(c.lastLine),
      updatedAt: num(c.updatedAt),
      role: cleanRole(c.role),
      project: str(c.project),
      seatAllowed: c.seatAllowed === true,
      seatConsented: c.seatConsented === true,
    })
  }
  return out.sort((a, b) => b.updatedAt - a.updatedAt || (sharedKey(a) < sharedKey(b) ? -1 : 1))
}

/** A shared chat's name as shown. */
export const sharedTitle = (c) => str(c?.name) || str(c?.title) || 'Shared chat'

/** The owner's first name or login, for "Alex's chat". */
export function ownerWord(owner) {
  const o = str(owner)
  if (!o) return 'Someone'
  const local = o.split('@')[0]
  return local || o
}

/** Its line under the name: "<owner> · via <link>". */
export const sharedSub = (c) => `${ownerWord(c.owner)} · via ${c.linkLabel || c.link}`

/** Its header line: "<owner>'s chat · via <link> · Viewer|Collaborator". */
export const sharedHeadLine = (c) =>
  `${ownerWord(c.owner)}'s chat · via ${c.linkLabel || c.link} · ${ROLE_WORDS[c.role]?.label ?? 'Viewer'}` +
  // Which model answers, and whose quota it uses (the owner's, until people bring their own).
  (str(c.agent) ? ` · ${agentName({ agent: c.agent, model: c.model })}, ${ownerWord(c.owner)}'s quota` : '')

/** Whether the agent is at work (a Stop applies). */
export const sharedWorking = (status) => ['running', 'starting', 'stopping', 'working', 'waiting'].includes(str(status))

/** The chats shared with this person; none from an older hub. */
export async function listShared(fetchImpl = globalThis.fetch) {
  try {
    return cleanShared(await call(fetchImpl, 'GET', '/api/shared'))
  } catch (err) {
    if (err?.status === 404) return []
    throw err
  }
}

const base = (c) => `/api/shared/${enc(str(c.link))}/${enc(str(c.id))}`

/** The media address of a shared chat's file. */
export const sharedMediaBase = (c) => `${base(c)}/media`

/** Its items changed since ms (0: the latest ones), and its thread. */
export async function fetchItems(c, since = 0, fetchImpl = globalThis.fetch) {
  const data = await call(fetchImpl, 'GET', `${base(c)}/items?since=${Math.max(0, Math.floor(num(since)))}`)
  return { thread: data?.thread && typeof data.thread === 'object' ? data.thread : {}, items: Array.isArray(data?.items) ? data.items : [] }
}

export async function sendShared(c, text, clientId, fetchImpl = globalThis.fetch, driver = null) {
  // driver: answered on the sender's own account (a teammate, P1); none: the owner's quota.
  return call(fetchImpl, 'POST', `${base(c)}/messages`, driver ? { text, clientId, driver } : { text, clientId })
}

export async function stopShared(c, fetchImpl = globalThis.fetch) {
  return call(fetchImpl, 'POST', `${base(c)}/interrupt`)
}

/**
 * The items held merged with the ones just fetched: each id once, the newer
 * copy kept (a fetched item replaces the held one unless it is older),
 * sorted by pos (then id).
 */
export function mergeItems(held, fetched) {
  const by = new Map()
  for (const it of Array.isArray(held) ? held : []) if (str(it?.id)) by.set(it.id, it)
  for (const it of Array.isArray(fetched) ? fetched : []) {
    if (!str(it?.id)) continue
    const had = by.get(it.id)
    if (!had || num(it.updatedAt) >= num(had.updatedAt)) by.set(it.id, it)
  }
  return [...by.values()].sort((a, b) => num(a.pos) - num(b.pos) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
}

/** The newest updatedAt held: the next poll's since. */
export const newestAt = (items) => (Array.isArray(items) ? items.reduce((m, it) => Math.max(m, num(it?.updatedAt)), 0) : 0)

/**
 * A media or attachment address of the owner's hub, as the receiver reaches
 * it: /api/media/<mid> (and /api/attachments/<id>) under the shared chat's
 * media path. Any other address is left as it is.
 */
export function rewriteMediaUrl(url, c) {
  const u = str(url)
  const m = u.match(/^\/api\/(?:media|attachments)\/([^/?#]+)(.*)$/)
  if (!m) return u
  return `${sharedMediaBase(c)}/${m[1]}${m[2]}`
}

/** A client id for a message (the hub drops a repeat of one). */
export function clientId(rand = Math.random, now = Date.now) {
  return `sh-${now().toString(36)}-${Math.floor(rand() * 1e9).toString(36)}`
}

/** The request card types, drawn read-only for a shared chat. */
export const REQUEST_TYPES = new Set(['approval', 'question', 'plan'])

/**
 * The page's list of chats shared with this person: loaded on first use,
 * on SHARED_EVENT, on focus, and every POLL_LIST_MS while the page is shown.
 */
export function createShared({ fetchImpl = (...a) => globalThis.fetch(...a), win = globalThis.window, doc = globalThis.document } = {}) {
  let list = []
  let loaded = false
  let loading = null
  let timer = null
  const subs = new Set()
  const tell = () => {
    for (const fn of [...subs]) fn(list)
  }
  const reload = () => {
    loading ??= listShared(fetchImpl)
      .then((l) => {
        list = l
        loaded = true
        tell()
      })
      .catch(() => {})
      .finally(() => {
        loading = null
      })
    return loading
  }
  let listening = false
  const listen = () => {
    if (listening || !win?.addEventListener) return
    listening = true
    win.addEventListener(SHARED_EVENT, reload)
    win.addEventListener('focus', reload)
    win.addEventListener('online', reload)
    timer = win.setInterval?.(() => {
      if (!doc || doc.visibilityState !== 'hidden') reload()
    }, POLL_LIST_MS)
  }
  return {
    list: () => list,
    loaded: () => loaded,
    reload,
    subscribe(fn) {
      subs.add(fn)
      listen()
      if (!loaded) reload()
      return () => subs.delete(fn)
    },
    stop() {
      if (timer) win?.clearInterval?.(timer)
      timer = null
      listening = false
    },
  }
}

let sharedStore = null
/** The page's one list of chats shared with this person. */
export function sharedStoreOf() {
  sharedStore ??= createShared()
  return sharedStore
}

/**
 * The shared chat open in this page (one at a time, over the main area):
 * set by the "Shared with me" rows, cleared by Back or by opening anything
 * else.
 */
export function createOpenShared() {
  let open = null
  const subs = new Set()
  return {
    get: () => open,
    set(c) {
      open = c ?? null
      for (const fn of [...subs]) fn(open)
    },
    subscribe(fn) {
      subs.add(fn)
      return () => subs.delete(fn)
    },
  }
}

let openStore = null
export function openSharedStore() {
  openStore ??= createOpenShared()
  return openStore
}

/**
 * Shared chats grouped as their owner shared them (Alex: a shared project
 * shows as that project, with all its chats): one group per owner and
 * project, then the chats in no project as a group with no name. Order kept.
 * @returns {{key: string, project: string, owner: string, chats: object[]}[]}
 */
export function groupShared(chats) {
  const groups = []
  const at = new Map()
  for (const c of chats ?? []) {
    const key = c.project ? `${c.link}/${c.owner}/${c.project}` : ''
    if (!at.has(key)) {
      at.set(key, groups.length)
      groups.push({ key, project: c.project || '', owner: c.owner || '', chats: [] })
    }
    groups[at.get(key)].chats.push(c)
  }
  return groups.sort((a, b) => (a.project ? 0 : 1) - (b.project ? 0 : 1))
}

/** Her consent that her own sign-in runs on the owner's machine while her turn runs (P1). */
export async function consentSeat(c, consent, fetchImpl = globalThis.fetch) {
  return call(fetchImpl, 'POST', `${base(c)}/seat`, { consent })
}

/** The words she agrees to before her own account answers in someone's chat. */
export const seatWarning = (owner) =>
  `Your Claude sign-in will be usable on ${owner}'s machine while your turn runs; ${owner} and their agents on that machine could read it.`

/**
 * An away turn (P2): the question answered by the person's own model on
 * their own Papaya (a chat of theirs made for it), the answer posted back
 * into the shared chat. Text only crosses.
 */
export async function sendAway(c, text, fetchImpl = globalThis.fetch, autoPost = false) {
  return call(fetchImpl, 'POST', `${base(c)}/away`, autoPost ? { text, autoPost: true } : { text })
}

/** Her latest away turn: {status: none|running|ready|sent|refused|failed, lease, answer, model, usedTools}. */
export async function awayState(c, fetchImpl = globalThis.fetch) {
  return call(fetchImpl, 'GET', `${base(c)}/away`)
}

/** Sends the answer she read back into the shared chat. */
export async function sendAwayAnswer(c, lease, fetchImpl = globalThis.fetch) {
  return call(fetchImpl, 'POST', `${base(c)}/away/${enc(lease)}/send`)
}
