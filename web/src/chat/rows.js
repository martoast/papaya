// Timeline entries -> rows (docs/chat/04-chat-ui.md 4.2). Pure and
// framework-free, so the folding rules are tested in Node.
//
// Rows are flat: an open fold or group is followed by its children, marked
// with `depth`. A row whose inputs did not change is the same object as last
// time (createRowBuilder), so its component does not re-render.
//
// Rules:
// - Work items (command, file change, read, search, web, tool) that finished
//   and sit next to each other become one group row: "Ran 3 commands, edited
//   2 files". A running one stays its own row (the live work row).
// - A finished run (completed, interrupted, failed) folds everything between
//   its user message and its answer under one line, "Worked for 3 m 12 s"
//   ("You stopped after 40 s", "Failed after 9 s"). Never folded: the final
//   answer, errors, a tool or command that failed (never grouped either),
//   approvals and questions still pending, todo lists, notices, the
//   checkpoint and compaction dividers. A steer starts a new
//   part, folded on its own. A stopped or failed run keeps its line even
//   when nothing folds under it (a text-only answer): count 0, not openable.
// - While a run is active and nothing in it is live (streaming text, a
//   running item, a pending request), a "Working for" row follows it.

import { formatElapsed } from './helpers/tick.js'
import { agentName, providerOf } from './timeline/agentWords.js'
import { engineChange } from './composer/driver.js'

const WORK = new Set(['command', 'file_change', 'file_read', 'search', 'web', 'tool'])
const FINISHED_RUN = new Set(['completed', 'interrupted', 'failed'])
const ACTIVE_RUN = new Set(['starting', 'running'])
const LIVE_ITEM = new Set(['running', 'pending', 'waiting'])

export const isWork = (entry) => WORK.has(entry.type)
const hasImages = (entry) => Array.isArray(entry.payload?.images) && entry.payload.images.length > 0
const isEmptyThinking = (entry) => entry.type === 'reasoning' && !entry.bodyOmitted && !(typeof entry.payload?.text === 'string' && entry.payload.text)
const isLive = (entry) => entry.overlay === true || entry.streaming === true || LIVE_ITEM.has(entry.status)
const isUser = (entry) => entry.type === 'user_message'
// A tool or command that failed. In a run that failed it never folds or
// groups away (T3 keeps a failed run's failures in view); its own row says
// what failed and why, in one line. In a run that completed it folds as usual
// (a grep with no match is not news), with its mark inside the group.
export const workFailed = (e) => isWork(e) && (e.status === 'failed' || e.payload?.failed === true || (Number.isInteger(e.payload?.exitCode) && e.payload.exitCode !== 0))

/**
 * Whether an entry stays visible when its finished turn folds.
 * @param {object} entry
 * @param {boolean} isAnswer  the part's closing assistant message
 */
export function neverFolds(entry, isAnswer, runFailed = false) {
  switch (entry.type) {
    case 'assistant_message':
      return isAnswer
    case 'error':
    case 'todo_list':
    case 'notice':
    case 'checkpoint': // the end of the turn: "4 files changed" (4.9)
    case 'compaction': // a divider in the conversation, not work
    case 'handoff': // where the conversation went to another agent
    case 'voice_call': // end-of-call divider ("Voice call · 3m 12s")
    case 'media': // a picture or video the agent shared: the proof
      return true
    case 'approval':
    case 'question':
    case 'plan':
      return entry.status === 'waiting' || entry.status === 'pending'
    case 'tool': // a tool that returned pictures: the proof stays in view
      return hasImages(entry) || (runFailed && workFailed(entry))
    default:
      return runFailed && workFailed(entry)
  }
}

const VERBS = {
  command: ['Ran', 'command', 'commands'],
  file_change: ['edited', 'file', 'files'],
  file_read: ['read', 'file', 'files'],
  search: ['searched', 'time', 'times'],
  web: ['fetched', 'page', 'pages'],
  tool: ['used', 'tool', 'tools'],
}

/**
 * The words of a group: "Ran 3 commands, edited 2 files".
 * @param {object[]} entries
 */
export function groupLabel(entries) {
  const counts = new Map()
  for (const e of entries) counts.set(e.type, (counts.get(e.type) ?? 0) + 1)
  const parts = []
  for (const [type, [verb, one, many]] of Object.entries(VERBS)) {
    const n = counts.get(type)
    if (!n) continue
    const word = type === 'search' ? `${n === 1 ? 'once' : `${n} ${many}`}` : `${n} ${n === 1 ? one : many}`
    parts.push(`${verb.toLowerCase()} ${word}`)
  }
  const text = parts.join(', ')
  return text.charAt(0).toUpperCase() + text.slice(1)
}

/**
 * The line of a folded part.
 * @param {{status: string, startedAt?: number, completedAt?: number}|undefined} run
 * @param {boolean} last  the run's last part (a steer ends the earlier ones)
 * @param {number|null} ms  duration of the part, when known
 */
export function foldLabel(run, last, ms) {
  const d = ms === null ? '' : ` ${formatElapsed(ms)}`
  if (!last || !run) return ms === null ? 'Worked' : `Worked for${d}`
  if (run.status === 'interrupted') return ms === null ? 'You stopped' : `You stopped after${d}`
  if (run.status === 'failed') return ms === null ? 'Failed' : `Failed after${d}`
  return ms === null ? 'Worked' : `Worked for${d}`
}

function partDuration(run, part, last) {
  if (last && run?.startedAt && run?.completedAt) return run.completedAt - run.startedAt
  let from = Infinity
  let to = -Infinity
  for (const e of part) {
    if (e.startedAt) from = Math.min(from, e.startedAt)
    if (e.completedAt) to = Math.max(to, e.completedAt)
  }
  return to >= from ? to - from : null
}

// Splits a run's entries into parts at each user message after the first.
function parts(entries) {
  const out = []
  let cur = []
  for (const e of entries) {
    if (isUser(e) && cur.length) {
      out.push(cur)
      cur = []
    }
    cur.push(e)
  }
  if (cur.length) out.push(cur)
  return out
}

// Rows for a list of visible entries: work groups for finished neighbours.
function withGroups(entries, ctx, depth, out) {
  const { open, children } = ctx
  let i = 0
  while (i < entries.length) {
    const e = entries[i]
    if (isWork(e) && !isLive(e) && !(ctx.keepFailed && workFailed(e))) {
      let j = i
      while (j < entries.length && isWork(entries[j]) && !isLive(entries[j]) && !(ctx.keepFailed && workFailed(entries[j]))) j++
      const members = entries.slice(i, j)
      if (members.length >= 2) {
        const key = `g:${members[0].id}`
        const isOpen = open.has(key)
        out.push({
          kind: 'group',
          key,
          depth,
          ids: members.map((m) => m.id),
          label: groupLabel(members),
          failed: members.filter((m) => m.status === 'failed').length,
          open: isOpen,
        })
        if (isOpen) for (const m of members) out.push({ kind: 'item', key: m.id, id: m.id, depth: depth + 1 })
        i = j
        continue
      }
    }
    // A subagent's own work nests under it while it is open.
    if (e.type === 'subagent') {
      const isOpen = open.has(`s:${e.id}`)
      out.push({ kind: 'item', key: e.id, id: e.id, depth, open: isOpen })
      const kids = children.get(e.id)
      if (kids && isOpen) withGroups(kids, ctx, depth + 1, out)
    } else out.push({ kind: 'item', key: e.id, id: e.id, depth })
    i++
  }
}

function runRows(run, all, ctx, out) {
  const { open } = ctx
  const finished = run && FINISHED_RUN.has(run.status)
  // The handoff that opened the run stands before it, a divider of its own.
  for (const e of all) if (e.type === 'handoff') out.push({ kind: 'item', key: e.id, id: e.id, depth: 0 })
  const entries = all.filter((e) => e.type !== 'handoff')
  const by = run ? ctx.byRun.get(run.id) : null
  const list = parts(entries)
  list.forEach((part, index) => {
    const last = index === list.length - 1
    // A part folds once its run finished, or once a later steer started.
    if (!finished && last) {
      if (by && index === 0 && isUser(part[0])) {
        withGroups(part.slice(0, 1), ctx, 0, out)
        out.push(by)
        withGroups(part.slice(1), ctx, 0, out)
      } else withGroups(part, ctx, 0, out)
      return
    }
    const user = isUser(part[0]) ? part[0] : null
    const body = user ? part.slice(1) : part
    let answer = -1
    for (let k = body.length - 1; k >= 0; k--) {
      if (body[k].type === 'assistant_message') {
        if (body[k].payload?.final === true || answer < 0) answer = k
        if (body[k].payload?.final === true) break
      }
    }
    // Only the part's last message counts as the answer when nothing says final.
    const hidden = []
    const kept = []
    // Undisclosed thinking (no text, no body to load) holds nothing to show:
    // a turn that was only an answer gets no work line at all.
    body.forEach((e, k) => {
      if (isEmptyThinking(e)) return
      ;(neverFolds(e, k === answer, run?.status === 'failed') ? kept : hidden).push(e)
    })
    if (user) out.push({ kind: 'item', key: user.id, id: user.id, depth: 0 })
    if (by && index === 0) out.push(by)
    // A stopped or failed turn says so even when it was only text (nothing to
    // fold): its line then has no steps to open.
    const ended = last && finished && run.status !== 'completed'
    if (hidden.length || ended) {
      const key = `f:${run?.id ?? 'none'}:${index}`
      const isOpen = open.has(key)
      out.push({
        kind: 'fold',
        key,
        depth: 0,
        runId: run?.id ?? null,
        label: foldLabel(run, last, partDuration(run, part, last)),
        count: hidden.length,
        open: isOpen,
      })
      if (isOpen) withGroups(hidden, ctx, 1, out)
    }
    // A failed run's failures stand alone, each its own one-line row.
    withGroups(kept, { ...ctx, keepFailed: run?.status === 'failed' }, 0, out)
  })
  if (run && ACTIVE_RUN.has(run.status) && !entries.some(isLive)) {
    out.push({ kind: 'working', key: `w:${run.id}`, depth: 0, runId: run.id, since: run.startedAt || run.requestedAt || 0 })
  }
}

/**
 * Builds rows from scratch (no identity reuse).
 * @param {object[]} entries  timeline entries in (pos, id) order
 * @param {object[]} runs
 * @param {Set<string>} [open]  keys of open folds and groups
 */
export function buildRows(all, runs, open = new Set()) {
  const byId = new Map(runs.map((r) => [r.id, r]))
  // Items with a parent in the list belong to that subagent, not the timeline.
  const ids = new Set(all.map((e) => e.id))
  const children = new Map()
  const entries = []
  for (const e of all) {
    // An outage notice whose outage ended is history, not news (retry.go).
    if (e.type === 'notice' && e.payload?.level === 'cleared') continue
    if (e.parentId && ids.has(e.parentId)) {
      if (!children.has(e.parentId)) children.set(e.parentId, [])
      children.get(e.parentId).push(e)
    } else entries.push(e)
  }
  const ctx = { open, children, byRun: answeredBy(runs, all) }
  const out = []
  let i = 0
  while (i < entries.length) {
    const runId = entries[i].runId
    let j = i + 1
    while (j < entries.length && entries[j].runId === runId) j++
    const block = entries.slice(i, j)
    // A queued message waits above the composer, not in the timeline (4.8).
    // One its sender took off the queue (queue.edit cancel) is gone: it was
    // never sent, and unlike a message that could not be sent, nobody needs
    // to be told.
    const runStatus = runId ? byId.get(runId)?.status : null
    if (runStatus === 'queued' || (runStatus === 'cancelled' && block.every((e) => e.type === 'user_message' && e.payload?.removed === true))) {
      i = j
      continue
    }
    if (runId) runRows(byId.get(runId), block, ctx, out)
    else withGroups(block, ctx, 0, out)
    i = j
  }
  // A run started with no item yet (its user message is in an earlier block
  // only when the hub reorders; normally the user message carries the run id).
  for (const run of runs) {
    if (ACTIVE_RUN.has(run.status) && !entries.some((e) => e.runId === run.id)) {
      out.push({ kind: 'working', key: `w:${run.id}`, depth: 0, runId: run.id, since: run.startedAt || run.requestedAt || 0 })
    }
  }
  return out
}

/**
 * Which agent answered each run, once a thread has had more than one (a run
 * that names its agent, or a handoff in the timeline). Before that every
 * answer is the thread's own agent's, and nothing is marked.
 * @returns {Map<string, object>} run id -> its "by" row
 */
export function answeredBy(runs, entries) {
  const rows = new Map()
  const agents = new Set(runs.map((r) => r.agent).filter(Boolean))
  if (agents.size >= 2 || entries.some((e) => e.type === 'handoff')) {
    for (const r of runs) {
      if (!r.agent) continue
      rows.set(r.id, { kind: 'by', key: `b:${r.id}`, depth: 0, runId: r.id, label: agentName(r), provider: providerOf(r.agent) })
    }
  }
  // A quiet divider where the model or effort changed between two runs of
  // the same agent (driver.js; T3's model-switch note): only what changed.
  let prev = null
  for (const r of runs) {
    if (!r.agent) continue
    if (prev && prev.agent === r.agent && !rows.has(r.id)) {
      const change = engineChange(prev, r)
      if (change) rows.set(r.id, { kind: 'by', key: `b:${r.id}`, depth: 0, runId: r.id, label: change, provider: providerOf(r.agent) })
    }
    prev = r
  }
  // Who paid (P1): once a chat's runs had more than one payer (a teammate on
  // their own account), each answer says whose quota it used.
  const payers = new Set(runs.map((r) => r.payer).filter(Boolean))
  if (payers.size > 1) {
    for (const r of runs) {
      if (!r.agent || !r.payer) continue
      const base = rows.get(r.id) ?? { kind: 'by', key: `b:${r.id}`, depth: 0, runId: r.id, label: agentName(r), provider: providerOf(r.agent) }
      rows.set(r.id, { ...base, label: `${base.label} · paid by ${String(r.payer).split('@')[0]}` })
    }
  }
  return rows
}

function sameRow(a, b) {
  if (a.kind !== b.kind || a.depth !== b.depth || a.open !== b.open || a.label !== b.label) return false
  if (a.id !== b.id || a.since !== b.since || a.count !== b.count || a.failed !== b.failed) return false
  if (a.ids === b.ids) return true
  if (!a.ids || !b.ids || a.ids.length !== b.ids.length) return false
  return a.ids.every((x, i) => x === b.ids[i])
}

/**
 * A builder that keeps row identity: an unchanged row is the same object, and
 * an unchanged list is the same array.
 */
export function createRowBuilder() {
  let last = []
  let byKey = new Map()
  return function build(entries, runs, open) {
    const fresh = buildRows(entries, runs, open)
    const next = fresh.map((row) => {
      const prev = byKey.get(row.key)
      return prev && sameRow(prev, row) ? prev : row
    })
    if (next.length === last.length && next.every((r, i) => r === last[i])) return last
    last = next
    byKey = new Map(next.map((r) => [r.key, r]))
    return last
  }
}
