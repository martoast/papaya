// Projects (Alex, 2026-12-19; as T3 Code's sidebar): chats grouped under a
// project, each project a name and a brief (the shared scope its agents
// get). Pure logic and the hub's API, unit-tested in Node.
//
// GET    /api/projects            -> [{id, name, brief, rev, createdAt, updatedAt, leadId, briefBy}], sorted by name
// POST   /api/projects {name, brief?}        -> 201 project; 409 name taken; 400 bad input
// PATCH  /api/projects/{id} {name?, brief?}  -> 200 project
// DELETE /api/projects/{id}                  -> 204 (its chats leave the project)
// A chat's project is thread.projectId; it moves with thread.set {projectId}.
// A change is announced on /api/events as {type: 'projects'}; themes.js
// passes it on to this page as PROJECTS_EVENT.
//
// Project leads (Alex, 2026-12-19): a project is made like a chat, a name
// and the machine and model of its lead, one chat that is the project's own
// orchestrator (POST /api/threads {projectId, projectLead: true}); the person
// talks the project's point out with it and the lead writes the brief
// (briefBy names who wrote it last: 'you', or the lead chat's name).

/** The window event a possible change of the list raises. */
export const PROJECTS_EVENT = 'papaya:projects'

export const MAX_NAME = 60
export const MAX_BRIEF = 8000

const str = (v) => (typeof v === 'string' ? v : '')
const num = (v) => (Number.isFinite(v) ? v : 0)

/** By name, case-insensitively, then by id. */
export const byName = (a, b) => a.name.localeCompare(b.name, undefined, { sensitivity: 'base' }) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)

/** Projects kept well-formed (an id and a name), each once, sorted by name. */
export function cleanProjects(list) {
  if (!Array.isArray(list)) return []
  const seen = new Set()
  const out = []
  for (const p of list) {
    if (!p || typeof p.id !== 'string' || !p.id || seen.has(p.id) || !str(p.name).trim()) continue
    seen.add(p.id)
    out.push({ id: p.id, name: str(p.name).trim(), brief: str(p.brief), rev: num(p.rev), createdAt: num(p.createdAt), updatedAt: num(p.updatedAt), leadId: str(p.leadId), briefBy: str(p.briefBy) })
  }
  return out.sort(byName)
}

/** What is wrong with a project as typed, in words; '' when it can be saved. */
export function projectProblem({ name = '', brief = '' } = {}, others = [], id = '') {
  const n = String(name).trim()
  if (!n) return 'Give the project a name.'
  if (n.length > MAX_NAME) return `The name can be at most ${MAX_NAME} characters.`
  if (String(brief).length > MAX_BRIEF) return `The brief can be at most ${MAX_BRIEF} characters.`
  if (others.some((p) => p.id !== id && p.name.toLowerCase() === n.toLowerCase())) return `There is already a project called “${n}”.`
  return ''
}

/** The name of project id, or '' when there is none (or it is not known here). */
export function projectName(projects, id) {
  if (!id) return ''
  return projects.find((p) => p.id === id)?.name ?? ''
}

const newest = (a, b) => (b.updatedAt ?? 0) - (a.updatedAt ?? 0) || (a.id < b.id ? -1 : 1)
// The project's lead first, then the newest.
const leadThenNewest = (a, b) => (b.projectLead ? 1 : 0) - (a.projectLead ? 1 : 0) || newest(a, b)

// A folder follows its last chat into Settled. Derive that state from
// the complete list so search cannot hide a member from a bulk action.
export function groupNav(nav, projects, { query = '', all = nav } = {}) {
  const known = new Map(projects.map((project) => [project.id, { project, rows: [], members: [] }]))
  for (const row of [...(all.rows ?? []), ...(all.working ?? []), ...(all.settled ?? [])]) {
    known.get(row.projectId)?.members.push(row)
  }
  for (const g of known.values()) g.settled = g.members.length > 0 && g.members.every((r) => r.settled)
  const keep = (list, settled = false) =>
    (list ?? []).filter((r) => {
      const g = known.get(r.projectId)
      if (!g || g.settled !== settled) return true
      g.rows.push(r)
      return false
    })
  const rows = keep(nav.rows)
  const working = keep(nav.working)
  const settled = keep(nav.settled, true)
  const groups = []
  const settledGroups = []
  for (const g of known.values()) {
    if (query.trim() && !g.rows.length) continue
    g.rows.sort(leadThenNewest)
    if (g.settled) settledGroups.push(g)
    else groups.push(g)
  }
  return { groups, rows, working, settledGroups, settled }
}

// Use the same server-side permission and busy checks as an individual
// chat. Bound concurrency and undo only the changes acknowledged by the hub.
export async function settleProject(group, actions, say, undo = false) {
  const restore = group.settled
  const pending = group.members.filter((r) => !!r.settled === restore)
  const changed = []
  const skipped = []
  async function worker() {
    while (pending.length) {
      const row = pending.shift()
      try {
        if (row.deleting) skipped.push(row)
        else {
          await (restore ? actions.unsettle(row.id) : actions.settle(row.id))
          changed.push({ ...row, settled: !restore })
        }
      } catch {
        skipped.push(row)
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(3, pending.length) }, worker))
  const verb = restore ? 'Unsettled' : 'Settled'
  const message = skipped.length
    ? verb + ' ' + changed.length + '. Unchanged: ' + skipped.slice(0, 2).map((r) => r.title).join(', ') + (skipped.length > 2 ? ' and ' + (skipped.length - 2) + ' more' : '') + '.'
    : verb + ' “' + group.project.name + '”.'
  say(message, changed.length && !undo ? () => settleProject({ ...group, settled: !restore, members: changed }, actions, say, true) : null)
}

// A project's status on its heading (Alex, 2026-12-20: "show the agents are
// working, like the status of the individual sessions"), so a closed folder
// still says what its chats are doing: the most pressing of its chats'
// statuses (needs you, then working, then background, limited, done), how
// many share it, and their names in the tooltip. null when all are idle.
const PROJECT_STATUS = [
  { status: 'approval', of: ['approval'], word: 'Needs you', tip: 'Waiting for your approval' },
  { status: 'answer', of: ['answer'], word: 'Needs you', tip: 'Waiting for your answer' },
  { status: 'failed', of: ['failed'], word: 'Failed', tip: 'Failed' },
  { status: 'working', of: ['working', 'setup'], word: 'Working', tip: 'Working' },
  { status: 'background', of: ['background'], word: 'Background', tip: 'Running in the background' },
  { status: 'limited', of: ['limited'], word: 'Limited', tip: 'Usage limit reached' },
  { status: 'unread', of: ['unread'], word: 'Done', tip: 'A new result' },
]

/** The heading's status for a project's rows (navModel rows), or null. */
export function projectStatus(rows) {
  const live = (rows ?? []).filter((r) => r && !r.deleting)
  for (const s of PROJECT_STATUS) {
    const hit = live.filter((r) => s.of.includes(r.status))
    if (!hit.length) continue
    const working = live.filter((r) => r.status === 'working' || r.status === 'setup')
    const also = s.status !== 'working' && working.length ? ` · ${working.length} working` : ''
    return {
      status: s.status,
      word: s.word,
      note: hit.length > 1 ? `${hit.length}` : '',
      tip: `${s.tip}: ${hit.map((r) => r.title).join(', ')}.${also ? ` Also working: ${working.map((r) => r.title).join(', ')}.` : ''}`,
      age: '',
      since: 0,
    }
  }
  return null
}

/** The localStorage key that remembers whether a project's group is folded. */
export const foldKey = (id) => `papaya.project.folded.${id}`

/** Whether project id's group is folded, in this browser. */
export function isFolded(id, storage = globalThis.localStorage) {
  try {
    // Closed unless opened here (Alex, 2026-12-20: all open was too much).
    return storage?.getItem(foldKey(id)) !== '0'
  } catch {
    return true
  }
}

/** Remembers whether project id's group is folded. */
export function setFolded(id, folded, storage = globalThis.localStorage) {
  try {
    storage?.setItem(foldKey(id), folded ? '1' : '0')
  } catch {
    // kept for this page only
  }
}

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
    const words = said || (res.status === 409 ? 'There is already a project with that name.' : res.status === 404 ? 'That project is gone.' : `Refused (${res.status}).`)
    throw { status: res.status, words }
  }
  return data
}

/** The caller's projects; none when the hub has no projects (an older hub answers 404). */
export async function listProjects(fetchImpl = globalThis.fetch) {
  try {
    return cleanProjects(await call(fetchImpl, 'GET', '/api/projects'))
  } catch (err) {
    if (err?.status === 404) return []
    throw err
  }
}

/** Creates a project, or changes one (with id). Resolves with it; rejects with {status, words}. */
export async function saveProject({ id = '', name, brief = '' }, fetchImpl = globalThis.fetch) {
  // A new project is made by its name alone (its lead writes the brief).
  const body = id || String(brief) ? { name: String(name).trim(), brief: String(brief) } : { name: String(name).trim() }
  const p = id ? await call(fetchImpl, 'PATCH', `/api/projects/${encodeURIComponent(id)}`, body) : await call(fetchImpl, 'POST', '/api/projects', body)
  const made = cleanProjects([p])[0] ?? null
  // A project just made here shows open: its first chat is the one in hand.
  if (!id && made?.id) setFolded(made.id, false)
  return made
}

/** Deletes a project; its chats stay, outside any project. */
export async function deleteProject(id, fetchImpl = globalThis.fetch) {
  await call(fetchImpl, 'DELETE', `/api/projects/${encodeURIComponent(id)}`)
}

/**
 * The page's list of projects: loaded on first use, again on PROJECTS_EVENT,
 * when the page comes back into view, and after a change made here.
 */
export function createProjects({ fetchImpl = (...a) => globalThis.fetch(...a), win = globalThis.window } = {}) {
  let list = []
  let loaded = false
  let loading = null
  const subs = new Set()
  const tell = () => {
    for (const fn of [...subs]) fn(list)
  }
  const reload = () => {
    loading ??= listProjects(fetchImpl)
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
    win.addEventListener(PROJECTS_EVENT, reload)
    win.addEventListener('focus', reload)
    win.addEventListener('online', reload)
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
    async save(p) {
      const saved = await saveProject(p, fetchImpl)
      await reload()
      return saved
    },
    async remove(id) {
      await deleteProject(id, fetchImpl)
      await reload()
    },
  }
}

let shared = null
/** The page's one list of projects. */
export function projectsStore() {
  shared ??= createProjects()
  return shared
}

/**
 * Makes a project with its lead chat: the project by name, then the lead
 * (body: the new chat's request, requestBody in sidebar/newThread.js) in it,
 * named as the project. A lead that cannot start takes its project back
 * with it, so no project is left without the chat it was made for.
 * Resolves with {project, thread, body}; rejects with {status, words}.
 * @param {{name: string, body: object}} p
 * @param {{save: (p: object) => Promise<object>, create: (body: object) => Promise<object>, remove: (id: string) => Promise<any>}} deps
 */
export async function startProjectLead({ name, body }, { save, create, remove }) {
  const project = await save({ name: String(name).trim() })
  if (!project?.id) throw { status: 0, words: 'The project could not be made.' }
  const leadBody = { ...body, name: project.name, projectId: project.id, projectLead: true }
  try {
    const thread = await create(leadBody)
    return { project, thread, body: leadBody }
  } catch (err) {
    await Promise.resolve(remove(project.id)).catch(() => {})
    throw err
  }
}

/** The chip by a chat's title: its project, and "Lead ·" on the project's lead. */
export function projectChipText(projects, thread) {
  const name = projectName(projects, thread?.projectId || '')
  if (!name) return ''
  return thread?.projectLead ? `Lead · ${name}` : name
}

/** Who wrote the brief, in words; '' when nobody has yet. */
export function briefByline(project) {
  if (!project?.brief?.trim()) return ''
  const by = project.briefBy || ''
  if (!by || by === 'you') return 'Written by you'
  return `Written by ${by}`
}

// Switching a project's lead (Alex, 2026-12-19). The hub keeps one live
// lead a project (thread.set {projectLead} by the person; a second lead is
// refused), so a switch is: the current lead stops, then the new one starts.
// A new lead that is refused gives the role back to the one before, so the
// project is never left without its lead by a failed switch.

/** The project's lead among its chats (rows or threads with projectId/projectLead); null when none. */
export function currentLead(chats, projectId) {
  return (chats ?? []).find((c) => c && c.projectId === projectId && c.projectLead === true) ?? null
}

/**
 * Makes chat id its project's lead. setLead(id, bool) sends thread.set
 * {projectLead} and rejects with {words} on a refusal.
 * @returns {Promise<void>}
 */
export async function swapLead(id, projectId, chats, setLead) {
  const before = currentLead(chats, projectId)
  if (before?.id === id) return
  if (before) await setLead(before.id, false)
  try {
    await setLead(id, true)
  } catch (err) {
    if (before) await Promise.resolve(setLead(before.id, true)).catch(() => {})
    throw err
  }
}

/** The lead entries of a chat's menu: on a project's chat, make it the lead, or (on the lead) stop being it. */
export function leadItems(row) {
  if (!row?.projectId) return []
  return row.projectLead ? [{ id: 'unlead', label: 'Stop being lead' }] : [{ id: 'lead', label: 'Make project lead' }]
}
