// Pure Conductor & Voice state logic (unit-tested in Node without a DOM):
// - finding / creating the person's pinned Conductor thread
// - formatting call durations & timers
// - reducing /ws/chat voice.state, voice.caption, and conductor.notice events
// - finding pending approvals across threads for the in-call approval banner

import { requestBody, machineChoices, lastMachine } from '../sidebar/newThread.js'
import { threadMachineName } from '../machineName.js'

/** Idle silence hang-up timeout (ms): 8 minutes, matching the hub's rule. */
export const IDLE_HANGUP_MS = 8 * 60 * 1000

/** Whether a thread is the caller's Conductor (flag, or temporary name "Conductor"). */
export function isConductor(t) {
  if (!t || t.archivedAt || t.deletingAt) return false
  return t.conductor === true || String(t.name || '').trim().toLowerCase() === 'conductor'
}

/** The model picker's providers for thread: Claude only for a Conductor
 * (it must run with no tools of its own, which only Claude can). */
export function conductorInstances(thread, instances = []) {
  if (!isConductor(thread) || !Array.isArray(instances)) return instances
  return instances.filter((i) => i?.driver === 'claude')
}

/** Find the caller's active Conductor thread in the shell thread list, or null. */
export function findConductor(threads = []) {
  if (!Array.isArray(threads)) return null
  return threads.find((t) => isConductor(t)) ?? null
}

/**
 * Ensures the caller has a Conductor thread, creating one via POST /api/threads
 * with `{ conductor: true }` if none exists yet. Handles 409 (already exists)
 * by returning the existing thread id from the response body.
 */
export async function ensureConductor({
  threads = [],
  machines = [],
  hosts = null,
  storage = null,
  fetchImpl = (...a) => globalThis.fetch(...a),
} = {}) {
  const existing = findConductor(threads)
  if (existing) return { thread: existing, created: false }

  const choices = machineChoices(machines, hosts, lastMachine(storage))
  const picked = choices.find((c) => !c.reason) ?? choices[0] ?? null
  const machine = picked?.name || ''
  const body = { ...requestBody(machine, { name: 'Conductor' }), conductor: true }

  let res
  try {
    res = await fetchImpl('/api/threads', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify(body),
    })
  } catch {
    throw new Error('Could not reach Papaya to start the Conductor.')
  }
  let data = null
  try {
    data = await res.json()
  } catch {
    data = null
  }
  if (res.status === 409) {
    const id = data?.threadId || data?.id || data?.thread?.id || ''
    if (id) {
      const found = threads.find((t) => t.id === id)
      return { thread: found ?? { id, name: 'Conductor', conductor: true, machine }, created: false }
    }
  }
  if (!res.ok) {
    const msg = typeof data?.error === 'string' && data.error.trim() ? data.error.trim() : `Could not start the Conductor (${res.status}).`
    const err = new Error(msg)
    err.status = res.status
    err.code = data?.code || ''
    throw err
  }
  const thread = data?.thread ?? data
  return { thread: { ...thread, conductor: true }, created: true, machine }
}

/** Human-friendly duration for the voice_call divider: "3m 12s" or "45s". */
export function formatCallDuration(ms) {
  const total = Math.max(0, Math.round((Number(ms) || 0) / 1000))
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  if (h > 0) return `${h}h ${m}m`
  if (m > 0) return `${m}m ${s}s`
  return `${s}s`
}

/** Monospace call timer for the docked bar: "03:12" or "1:04:05". */
export function formatCallTimer(ms) {
  const total = Math.max(0, Math.floor((Number(ms) || 0) / 1000))
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  const pad = (n) => String(n).padStart(2, '0')
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${pad(m)}:${pad(s)}`
}

/** Up to two initials of a name, for the call screen's avatar. */
export function callInitials(name) {
  const words = String(name || '').trim().split(/\s+/).filter(Boolean)
  if (words.length === 0) return 'C'
  return words
    .slice(0, 2)
    .map((w) => [...w][0].toUpperCase())
    .join('')
}

/** Plain-word status under the orb on the ambient presence view. */
export function voiceStateLabel(state, muted = false, woken = false) {
  if (state === 'connecting') return woken ? 'Waking…' : 'Connecting…'
  if (state === 'ended') return 'Asleep'
  if (muted) return 'Muted'
  switch (state) {
    case 'listening':
      return 'Listening'
    case 'thinking':
      return 'Thinking…'
    case 'speaking':
      return 'Speaking'
    case 'paused':
      return 'Paused'
    default:
      return 'Present'
  }
}

/** Normalized visual state for the ambient orb and wake indicators. */
export function voicePresenceState(vs) {
  if (!vs?.active) return 'idle'
  if (vs.muted) return 'muted'
  if (vs.state === 'connecting' && vs.woken) return 'waking'
  return vs.state || 'listening'
}

/** Plain-word suffix for voice_call divider's endedBy field. */
export function voiceCallEndedWords(endedBy) {
  switch (endedBy) {
    case 'idle':
      return 'ended (idle)'
    case 'cap':
      return 'time limit'
    case 'replaced':
      return 'moved to another device'
    case 'revoked':
      return 'access revoked'
    case 'error':
      return 'disconnected'
    default:
      return ''
  }
}

function voiceEndMessage(reason) {
  switch (reason) {
    case 'replaced':
      return 'Call moved to another device.'
    case 'revoked':
      return 'Call ended because this device can no longer approve (session expired or access revoked).'
    case 'cap':
      return 'Session reached the 30-minute limit.'
    case 'error':
      return 'Voice session disconnected.'
    default:
      // Clean endings (you, done, idle, voice, sleep) quietly return to sleep.
      return ''
  }
}

/** Initial ephemeral voice UI state (never persisted to storage). */
export function initialVoiceState() {
  return {
    active: false,
    callId: '',
    threadId: '',
    state: 'idle', // idle | connecting | listening | thinking | speaking | paused | ended
    muted: false,
    woken: false,
    startedAt: 0,
    reason: '',
    error: null, // { message, code }
    caption: null, // { who: 'you'|'agent', text: string, final: boolean }
    captions: [], // recent ephemeral turns: [{ id, who, text, final, at }]
    activity: null, // { kind: 'working'|'done'|'failed'|'info', text, threadId?, about?, at }
    outputs: [], // [{ id, label }] audio outputs the browser lets us pick
    outputId: '', // '' = the system default
    notices: [], // [{ id, threadId, targetThreadId, about, kind, text, followUp, at }]
    focusEvent: null, // { id, kind: 'chat'|'tab', threadId, tabId, name, at }
  }
}

const MAX_NOTICES = 3
const MAX_CAPTIONS = 3

function pushCaption(prevList, entry, now) {
  const list = Array.isArray(prevList) ? prevList : []
  const last = list[list.length - 1]
  if (last && last.who === entry.who && !last.final) {
    return [...list.slice(0, -1), { ...last, text: entry.text, final: entry.final, at: now }]
  }
  const id = `${entry.who}:${now}:${list.length}`
  return [...list, { id, ...entry, at: now }].slice(-MAX_CAPTIONS)
}

/**
 * noticeBody is a watch notice's words without its agent's name, with the
 * attribution the Conductor's inbox gives (still working; in a turn of its
 * own): the banner and the call's activity line both show it.
 */
export function noticeBody(item) {
  let body = item.text || (item.kind === 'waiting' ? 'Waiting on you' : item.kind === 'failed' ? 'Failed' : item.kind === 'info' ? 'Update' : item.kind === 'self' ? 'Turn of its own' : 'Turn ended')
  // A turn that ended with the agent still working is not "done".
  if (item.working) body += ' (still working)'
  // A failure or a request in a turn the agent began by itself: which task
  // it belongs to is not known.
  if (item.runId && item.kind !== 'self') body += ' (in a turn of its own)'
  return body
}

function noticeActivityText(item) {
  const body = noticeBody(item)
  return item.about ? `${item.about}: ${body}` : body
}

/** Plain person-authored message sent to Conductor when tapping "Go ahead" on a watch follow-up. */
export function followUpPrompt(notice) {
  const next = String(notice?.followUp || '').trim()
  if (!next) return ''
  const about = String(notice?.about || '').trim()
  return about ? `${about} finished — go ahead: ${next}` : `Go ahead: ${next}`
}

/**
 * Pure reducer for /ws/chat Conductor & Voice events:
 * - voice.state
 * - voice.caption (ephemeral, never stored)
 * - voice.activity (optional hub activity update, e.g. "Sent to the builder…")
 * - conductor.notice
 */
export function applyVoiceEvent(prev, frame, now = Date.now()) {
  if (!frame || typeof frame !== 'object') return prev
  if (frame.type === 'voice.state') {
    if (prev.callId && frame.callId && frame.callId !== prev.callId) return prev
    const nextState = typeof frame.state === 'string' ? frame.state : prev.state
    const ended = nextState === 'ended'
    const reason = typeof frame.reason === 'string' ? frame.reason : ''
    const endMsg = ended ? voiceEndMessage(reason) : ''
    const inlineAct = typeof frame.activity === 'string' && frame.activity.trim() ? frame.activity.trim() : ''
    const nextActivity = ended
      ? null
      : inlineAct
        ? { kind: nextState === 'thinking' ? 'working' : 'info', text: inlineAct, threadId: frame.threadId || prev.threadId, about: '', at: now }
        : prev.activity
    return {
      ...prev,
      active: !ended,
      callId: frame.callId || prev.callId,
      threadId: frame.threadId || prev.threadId,
      state: nextState,
      woken: ended ? false : prev.woken,
      reason,
      caption: ended ? null : prev.caption,
      captions: ended ? [] : prev.captions,
      activity: nextActivity,
      error: endMsg ? { message: endMsg, code: '' } : prev.error,
    }
  }
  if (frame.type === 'voice.caption') {
    if (prev.callId && frame.callId && frame.callId !== prev.callId) return prev
    const text = typeof frame.text === 'string' ? frame.text.trim() : ''
    if (!text) return prev
    const entry = {
      who: frame.who === 'agent' ? 'agent' : 'you',
      text,
      final: frame.final === true,
    }
    const nextActivity = entry.who === 'you' && prev.activity?.kind === 'done' ? null : prev.activity
    return {
      ...prev,
      caption: entry,
      captions: pushCaption(prev.captions, entry, now),
      activity: nextActivity,
    }
  }
  if (frame.type === 'voice.activity') {
    if (prev.callId && frame.callId && frame.callId !== prev.callId) return prev
    const text = typeof frame.text === 'string' ? frame.text.trim() : ''
    if (!text) return { ...prev, activity: null }
    const kind = frame.kind === 'done' || frame.kind === 'failed' || frame.kind === 'info' ? frame.kind : 'working'
    return {
      ...prev,
      activity: {
        kind,
        text,
        threadId: typeof frame.threadId === 'string' ? frame.threadId : prev.threadId,
        about: typeof frame.about === 'string' ? frame.about : '',
        at: now,
      },
    }
  }
  if (frame.type === 'conductor.notice') {
    const targetThreadId = typeof frame.targetThreadId === 'string' ? frame.targetThreadId : ''
    const followUp = typeof frame.followUp === 'string' ? frame.followUp.trim() : ''
    const item = {
      id: `${frame.threadId || ''}:${frame.about || ''}:${now}`,
      threadId: frame.threadId || '',
      targetThreadId,
      about: typeof frame.about === 'string' ? frame.about : '',
      kind: ['waiting', 'failed', 'info', 'self'].includes(frame.kind) ? frame.kind : 'done',
      text: typeof frame.text === 'string' ? frame.text : '',
      working: typeof frame.working === 'string' ? frame.working : '',
      runId: typeof frame.runId === 'string' ? frame.runId : '',
      followUp,
      at: now,
    }
    const rest = prev.notices.filter((n) => n.about !== item.about || n.kind !== item.kind)
    return {
      ...prev,
      notices: [item, ...rest].slice(0, MAX_NOTICES),
      activity: prev.active
        ? {
            // A watch notice is news, never a confirmed completion: a turn
            // ending does not say the task is done, so no done cue for it.
            kind: item.kind === 'failed' ? 'failed' : 'info',
            text: noticeActivityText(item),
            threadId: targetThreadId || item.threadId,
            about: item.about,
            followUp,
            noticeId: item.id,
            at: now,
          }
        : prev.activity,
    }
  }
  if (frame.type === 'conductor.focus') {
    const kind = frame.kind === 'tab' ? 'tab' : 'chat'
    const threadId = typeof frame.threadId === 'string' ? frame.threadId : ''
    const tabId = typeof frame.tabId === 'string' ? frame.tabId : ''
    const name = typeof frame.name === 'string' ? frame.name.trim() : ''
    if (kind === 'tab' ? !tabId : !threadId) return prev
    const id = `${kind}:${kind === 'tab' ? tabId : threadId}:${now}`
    return {
      ...prev,
      focusEvent: { id, kind, threadId, tabId, name, at: now },
      activity: prev.active
        ? {
            kind: 'info',
            text: name ? `Opened ${name}` : 'Opened on screen',
            threadId: threadId || prev.threadId,
            about: name,
            at: now,
          }
        : prev.activity,
    }
  }
  return prev
}

/**
 * Single calm "what it's doing" line for the ambient presence view,
 * derived from explicit activity/notices, pending approvals, or live state.
 */
export function voiceActivityLine(vs, threads = [], machineName = (t) => threadMachineName(t)) {
  if (!vs?.active) return null
  if (vs.activity?.text) return vs.activity
  const approvals = pendingApprovals(threads, machineName)
  if (approvals.length > 0) {
    const first = approvals[0]
    return {
      kind: 'waiting',
      text: `Approval waiting${first.machine ? ` on ${first.machine}` : ''} · ${first.title}`,
      threadId: first.threadId,
    }
  }
  const conductor = threads.find((t) => t.id === vs.threadId) || findConductor(threads)
  if (conductor?.status === 'working') {
    return {
      kind: 'working',
      text: 'Working in Conductor…',
      threadId: conductor.id,
    }
  }
  if (vs.state === 'thinking') {
    return { kind: 'working', text: 'Working on it…', threadId: vs.threadId || '' }
  }
  if (vs.state === 'connecting' && vs.woken) {
    return { kind: 'waking', text: 'Heard “Hey Jarvis”', threadId: vs.threadId || '' }
  }
  return null
}

/**
 * Pending approval requests across all threads in the shell, for the in-call
 * approval jump banner ("Approval waiting on hp — Open").
 */
export function pendingApprovals(threads = [], machineName = (t) => threadMachineName(t)) {
  if (!Array.isArray(threads)) return []
  const out = []
  for (const t of threads) {
    if (!t || t.archivedAt || t.deletingAt) continue
    const kind = t.attention?.kind || ''
    const needsApproval = kind === 'approval' || (t.pendingApprovals > 0)
    if (!needsApproval) continue
    out.push({
      threadId: t.id,
      title: t.name || t.title || 'Chat',
      machine: machineName(t) || '',
    })
  }
  return out
}
