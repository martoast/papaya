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

/** Plain-word status label for the docked call bar. */
export function voiceStateLabel(state, muted = false) {
  if (state === 'connecting') return 'Connecting…'
  if (state === 'ended') return 'Call ended'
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
      return 'On call'
  }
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
    case 'idle':
      return 'Call ended after silence.'
    case 'cap':
      return 'Call reached the 60-minute limit.'
    case 'error':
      return 'Call disconnected.'
    default:
      return ''
  }
}

/** Countdown string ("1:45" or "0:00") for a voice draft's expiry, or '' if unset. */
export function draftRemaining(expiresAt, now = Date.now()) {
  if (!expiresAt) return ''
  const remMs = Math.max(0, Number(expiresAt) - now)
  const s = Math.ceil(remMs / 1000)
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`
}

/** Initial ephemeral voice UI state (never persisted to storage). */
export function initialVoiceState() {
  return {
    active: false,
    callId: '',
    threadId: '',
    state: 'idle', // idle | connecting | listening | thinking | speaking | paused | ended
    muted: false,
    startedAt: 0,
    reason: '',
    error: null, // { message, code }
    caption: null, // { who: 'you'|'agent', text: string, final: boolean }
    drafts: [], // [{ draftId, callId, threadId, to, text, expiresAt, busy, error }]
    draftAlert: null, // { kind: 'error'|'info', message, draftId }
    notices: [], // [{ id, threadId, about, kind, text, at }]
  }
}

const MAX_NOTICES = 3

/**
 * Pure reducer for /ws/chat Conductor & Voice events:
 * - voice.state
 * - voice.caption (ephemeral, never stored)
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
    return {
      ...prev,
      active: !ended,
      callId: frame.callId || prev.callId,
      threadId: frame.threadId || prev.threadId,
      state: nextState,
      reason,
      caption: ended ? null : prev.caption,
      drafts: ended ? [] : prev.drafts,
      draftAlert: ended ? null : prev.draftAlert,
      error: endMsg ? { message: endMsg, code: '' } : prev.error,
    }
  }
  if (frame.type === 'voice.caption') {
    if (prev.callId && frame.callId && frame.callId !== prev.callId) return prev
    const text = typeof frame.text === 'string' ? frame.text.trim() : ''
    if (!text) return prev
    return {
      ...prev,
      caption: {
        who: frame.who === 'agent' ? 'agent' : 'you',
        text,
        final: frame.final === true,
      },
    }
  }
  if (frame.type === 'voice.draft') {
    if (prev.callId && frame.callId && frame.callId !== prev.callId) return prev
    const draftId = typeof frame.draftId === 'string' ? frame.draftId : ''
    const text = typeof frame.text === 'string' ? frame.text : ''
    if (!draftId || !text) return prev
    const draft = {
      draftId,
      callId: frame.callId || prev.callId,
      threadId: frame.threadId || prev.threadId,
      to: typeof frame.to === 'string' && frame.to.trim() ? frame.to.trim() : 'Conductor',
      text,
      expiresAt: Number(frame.expiresAt) || 0,
      busy: '',
      error: null,
    }
    const rest = (prev.drafts ?? []).filter((d) => d.draftId !== draftId)
    return {
      ...prev,
      drafts: [...rest, draft],
      draftAlert: prev.draftAlert?.draftId === draftId ? null : prev.draftAlert,
    }
  }
  if (frame.type === 'voice.draft.closed') {
    if (prev.callId && frame.callId && frame.callId !== prev.callId) return prev
    const draftId = typeof frame.draftId === 'string' ? frame.draftId : ''
    if (!draftId) return prev
    const nextDrafts = (prev.drafts ?? []).filter((d) => d.draftId !== draftId)
    let draftAlert = prev.draftAlert
    if (frame.state === 'failed') {
      const msg = typeof frame.error === 'string' && frame.error.trim() ? frame.error.trim() : 'Could not send voice draft.'
      draftAlert = { kind: 'error', message: msg, draftId }
    } else if (frame.state === 'expired') {
      draftAlert = { kind: 'info', message: 'Voice draft expired before it was sent.', draftId }
    } else if (draftAlert?.draftId === draftId) {
      draftAlert = null
    }
    return {
      ...prev,
      drafts: nextDrafts,
      draftAlert,
    }
  }
  if (frame.type === 'conductor.notice') {
    const item = {
      id: `${frame.threadId || ''}:${frame.about || ''}:${now}`,
      threadId: frame.threadId || '',
      about: typeof frame.about === 'string' ? frame.about : '',
      kind: frame.kind === 'waiting' || frame.kind === 'failed' ? frame.kind : 'done',
      text: typeof frame.text === 'string' ? frame.text : '',
      at: now,
    }
    const rest = prev.notices.filter((n) => n.about !== item.about || n.kind !== item.kind)
    return {
      ...prev,
      notices: [item, ...rest].slice(0, MAX_NOTICES),
    }
  }
  return prev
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
