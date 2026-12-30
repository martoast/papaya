// Text follows the active turn when possible. The clock requests a separate
// turn. The hub decides against live state so a stale page cannot force delivery.
// Rules held here (14 as amended by 12 Part 5):
// - A valid Send clears the composer and shows the message in the same
//   paint (outbox.js); a refusal puts the text back in front of anything
//   typed since, with the reason; an unknown outcome keeps the message on
//   screen with "Send again", which cannot send twice.
// - Stop shows "Stopping…" with a timer; after 10 s it offers Force stop.
//   When the stop lands, the button in its place ignores clicks for 500 ms.
// - Stop, and the pickers' neighbours, do not take focus from the text.
// - Enter sends on a desktop keyboard; on a touch screen Enter is a new line
//   and the button sends. Arrow up in an empty composer recalls the last prompt.
// - Keys typed anywhere in the active chat land here (composerFocus.js).
// - Banners above the composer keep a fixed order and never trade places.

import './composer.css'
import { replies } from '../reply/reply.js'
import { ReplyQuote } from '../reply/ReplyQuote.jsx'
import { ReplyThumb } from '../timeline/items.jsx'
import { agentWord } from '../timeline/agentWords.js'
import { UsageMeter } from '../usage/UsageBars.jsx'
import { limitsFor, summarize, usageKey } from '../usage/usage.js'
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { useThreadValue } from '../timeline/Timeline.jsx'
import { Elapsed, useDelayed } from '../timeline/bits.jsx'
import { installComposerFocus } from '../helpers/composerFocus.js'
import { matches } from '../shortcuts.js'
import { chatTitle } from '../sidebar/navModel.js'
import { RequestBanner } from '../requests/RequestCard.jsx'
import { ApprovalGate } from '../requests/ApprovalGate.jsx'
import { VoiceButton } from './VoiceButton.jsx'
import { modelName } from './modelName.js'
import { modelGroups, currentProvider, modelEfforts, providerInstances, effortLabel, resolveCatalogModel } from './modelGroups.js'
import { ModelPicker } from './ModelPicker.jsx'
import { driverFor, driverLabel } from './driver.js'
import { fetchAccounts } from '../sidebar/NewThread.jsx'
import { openThemeSheetLazy } from '../lazyFallback.jsx'
import { Sheet } from '../sheet/Sheet.jsx'
import { createPortal } from 'preact/compat'
import { FILES_OFF, limitsFrom, pickerAccept, sendState } from './attachments.js'
import { attachmentQueue } from './attachmentQueue.js'

/** Why a send with attachments cannot go yet, in words. */
const blockedWords = (items) => (items.some((a) => a.status === 'stale') ? 'Upload the marked image again, or remove it.' : 'Retry or remove the attachment that failed.')

/** The thread's attachments, re-rendering on every change. */
function useAttachments(queue, threadId) {
  const [list, setList] = useState(() => queue.list(threadId))
  useEffect(() => {
    setList(queue.list(threadId))
    return queue.subscribe(threadId, () => setList(queue.list(threadId)))
  }, [queue, threadId])
  return list
}

function AttachmentStrip({ items, onRemove, onRetry, onAgain }) {
  if (!items.length) return null
  return (
    <ul class="chat-attach-strip" aria-label="Attachments">
      {items.map((a) => (
        <li key={a.key} class="chat-attach-tile" data-status={a.status} data-kind={a.kind} title={a.error || a.name}>
          {a.preview ? (
            <img
              class="chat-attach-thumb"
              src={a.preview}
              alt=""
              // A picture this browser cannot draw (a HEIC on a desktop): its kind instead of a broken image.
              onError={(e) => {
                e.currentTarget.hidden = true
                e.currentTarget.nextElementSibling?.removeAttribute('hidden')
              }}
            />
          ) : null}
          <span class="chat-attach-file" aria-hidden="true" hidden={a.preview ? true : undefined}>
            {(a.name.split('.').pop() || 'file').slice(0, 4).toUpperCase()}
          </span>
          <span class="chat-sr">{a.name}</span>
          {a.error === FILES_OFF ? <span class="chat-attach-note">Not supported yet</span> : null}
          {a.status === 'failed' && !a.retryable && a.error !== FILES_OFF ? (
            <span class="chat-attach-why" role="note" aria-label={`${a.name}: ${a.error}`}>
              !
            </span>
          ) : null}
          {a.status === 'uploading' || a.status === 'preparing' || a.status === 'queued' ? (
            <span class="chat-attach-progress" role="status" aria-label={`${a.name}: uploading`}>
              {a.status === 'uploading' ? `${Math.round((a.progress || 0) * 100)}%` : '…'}
            </span>
          ) : null}
          {a.status === 'stale' ? (
            <button type="button" class="chat-attach-again" aria-label={`${a.file ? 'Upload again' : 'Pick again'}: ${a.name}`} onClick={() => onAgain(a)}>
              {a.file ? 'Upload again' : 'Pick again'}
            </button>
          ) : null}
          {a.status === 'failed' && a.retryable ? (
            <button type="button" class="chat-attach-retry" aria-label={`Retry ${a.name}: ${a.error}`} onClick={() => onRetry(a.key)}>
              ↻
            </button>
          ) : null}
          <button type="button" class="chat-attach-remove" aria-label={`Remove ${a.name}`} onClick={() => onRemove(a.key)}>
            ×
          </button>
        </li>
      ))}
    </ul>
  )
}
import { threadMachineName } from '../machineName.js'
import { insertTranscript } from './voiceInsert.js'
import { conductorInstances } from '../conductor/conductor.js'

export const FORCE_AFTER_MS = 10_000
export const STOP_GUARD_MS = 500

const ACTIVE = new Set(['starting', 'running', 'waiting', 'stopping'])
const EMPTY = Object.freeze([])

export const PERM_MODES = [
  ['supervised', 'Supervised'],
  ['accept-edits', 'Accept edits'],
  ['auto', 'Auto'],
  ['full', 'Full access'],
  ['plan', 'Plan'],
]

/**
 * The permission modes the hub can serve now. Plan mode is out of the pilot:
 * offered only when the hello grants planMode, or the thread is already in it.
 */
export function permModes(can, current) {
  return PERM_MODES.filter(([v]) => v !== 'plan' || can('planMode') || current === 'plan')
}

/**
 * Whether a chat shows a permission picker at all. Every chat starts in Auto
 * and Auto needs no control: the picker appears only on a chat that is in
 * another mode, so the mode is never hidden and can be put back to Auto.
 */
export function showsPermPicker(mode) {
  return typeof mode === 'string' && mode !== '' && mode !== 'auto'
}

// The picker lists the model aliases the hub's hello offers. "Default"
// clears the choice (11.4: never sent as a model id); the thread's own model
// is kept in the list so the picker can show it.
const label = (m) => m.charAt(0).toUpperCase() + m.slice(1)

/** The model picker's options: Default, the hello's models, and the thread's own model. */
export function modelOptions(current, models = []) {
  const list = [['', 'Default'], ...models.map((m) => [m, label(m)])]
  if (current && !list.some(([v]) => v === current)) list.splice(1, 0, [current, modelName(current)])
  return list
}

const selectThread = (store, id) => store.selectThread(id)
const selectRuns = (store, id) => store.selectThreadState(id)?.runs ?? EMPTY
const selectClosed = (store, id) => store.selectThreadState(id)?.closed ?? null
const selectPending = (store, id) => store.selectPendingRequest(id)
const DIGIT = /^[1-9]$/
const editable = (el) => el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName))

const coarse = () => globalThis.matchMedia?.('(pointer: coarse)').matches === true
const clockTime = (ms) => new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })

function useSocketState(socket) {
  const [state, setState] = useState(socket.state)
  useEffect(() => {
    const off = socket.watchState(setState)
    setState(socket.state) // it may have changed between the render and now
    return off
  }, [socket])
  return state
}

function useOutbox(outbox, threadId) {
  const [list, setList] = useState(() => outbox.list(threadId))
  useEffect(() => {
    setList(outbox.list(threadId))
    return outbox.subscribe(threadId, () => setList(outbox.list(threadId)))
  }, [outbox, threadId])
  return list
}

/** Why a change to a queued message did not happen, in words. */
export function queueErrorText(err, done) {
  if (err?.code === 'offline') return `Not connected: the queued message was not ${done}.`
  if (err?.code === 'unknown' || err?.code === 'pending') return `No answer from Papaya: the queued message may not have been ${done}. Check it before trying again.`
  if (err?.code === 'conflict' || err?.code === 'not_found') return `That message had already gone to the agent, so it was not ${done}.`
  return `Not ${done}: ${err?.ack?.error || err?.message || err?.code || 'refused'}`
}

function PencilIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M12 20h9" />
      <path d="M16.5 3.5a2.12 2.12 0 0 1 3 3L7 19l-4 1 1-4z" />
    </svg>
  )
}

// The words of the messages waiting, as one value: rewording one changes its
// item and no run, and the queue must still be drawn again.
const selectQueuedWords = (store, id) =>
  (store.selectThreadState(id)?.runs ?? [])
    .filter((r) => r.status === 'queued')
    .map((r) => `${r.id}\u0000${store.selectEntry(id, r.userItemId)?.payload?.text ?? ''}`)
    .join('\u0001')

// Messages waiting behind the run that is working (04 4.8). Where the hub
// carries out queue.edit, each can be reworded in place (it keeps its turn in
// the queue and its attachments) or removed before it reaches the agent.
// A message that starts while its new wording is still being typed gives the
// wording back through onLost, so it is never thrown away.
function Queue({ store, threadId, runs, socket, editable, canJoin, live, onError, onLost, announce }) {
  const [editing, setEditing] = useState(null) // { runId, was, text } while a message is being reworded
  const [busy, setBusy] = useState('') // the run whose change waits for its answer
  const field = useRef(null)
  useThreadValue(store, threadId, selectQueuedWords)
  const queued = runs.filter((r) => r.status === 'queued').sort((a, b) => (a.queuePos ?? 0) - (b.queuePos ?? 0))
  const textOf = (r) => String(store.selectEntry(threadId, r.userItemId)?.payload?.text ?? '')
  const gone = editing !== null && !queued.some((r) => r.id === editing.runId)
  useEffect(() => {
    if (!gone) return
    if (editing.text.replace(/\s+$/, '') !== editing.was) onLost(editing.text)
    setEditing(null)
  }, [gone])
  // Another chat: nothing of this one's stays open.
  useEffect(() => {
    setEditing(null)
    setBusy('')
  }, [threadId])
  // The field opens with the caret after the last word, as tall as its text.
  // Before the paint (a layout effect): placed after it, the caret could land
  // after typing had already begun, moving it and appending to the old words
  // instead of replacing them (seen in the queue-edit browser test).
  const editingId = editing?.runId ?? ''
  useLayoutEffect(() => {
    const el = field.current
    if (!el) return
    el.focus()
    el.setSelectionRange(el.value.length, el.value.length)
  }, [editingId])
  useLayoutEffect(() => {
    const el = field.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, Math.round(window.innerHeight * 0.3))}px`
  }, [editingId, editing?.text])
  if (!queued.length) return null

  const change = (run, command, done, then) => {
    setBusy(run.id)
    socket
      .send({ type: 'queue.edit', threadId, runId: run.id, ...command })
      .then(then, (err) => {
        // The message started first: its row has left the queue, and new
        // wording, if any, went back to the composer (above).
        if (command.op === 'edit' && (err?.code === 'conflict' || err?.code === 'not_found')) return
        onError(queueErrorText(err, done))
      })
      .finally(() => setBusy((b) => (b === run.id ? '' : b)))
  }
  const remove = (run) => change(run, { op: 'cancel' }, 'removed', () => announce('Queued message removed', 'queue'))
  const save = (run) => {
    const value = editing.text.replace(/\s+$/, '')
    if (value === editing.was) return setEditing(null)
    const hasFiles = (store.selectEntry(threadId, run.userItemId)?.payload?.attachments ?? []).length > 0
    if (!value.trim() && !hasFiles) return onError('The message would be empty. Remove it instead.')
    change(run, { op: 'edit', newText: value }, 'changed', () => {
      setEditing((e) => (e?.runId === run.id ? null : e))
      announce('Queued message changed', 'queue')
    })
  }
  const onKeyDown = (e, run) => {
    if (e.isComposing || e.keyCode === 229) return
    if (e.key === 'Escape') {
      e.preventDefault()
      e.stopPropagation()
      setEditing(null)
    } else if (matches(e, 'send') && !coarse()) {
      e.preventDefault()
      e.stopPropagation()
      if (busy !== run.id) save(run)
    }
  }

  return (
    <ol class="chat-queue" aria-label="Queued messages">
      {queued.map((r) => {
        const text = textOf(r)
        const message = store.selectEntry(threadId, r.userItemId)?.payload
        const promote = canJoin && message?.sender?.kind === 'human' && !message.attachments?.length && !message.driver && !message.joinRun
        const waiting = busy === r.id
        if (editing?.runId === r.id)
          return (
            <li key={r.id} class="chat-queue-item" data-editing="true">
              <textarea
                ref={field}
                class="chat-queue-field"
                rows={1}
                aria-label="Waiting message"
                value={editing.text}
                disabled={waiting}
                onInput={(e) => setEditing({ ...editing, text: e.currentTarget.value })}
                onKeyDown={(e) => onKeyDown(e, r)}
              />
              <span class="chat-queue-acts">
                <button type="button" class="chat-btn" disabled={waiting} onClick={() => setEditing(null)}>
                  Cancel
                </button>
                <button type="button" class="chat-btn chat-queue-save" disabled={waiting || !live} onClick={() => save(r)}>
                  {waiting ? 'Saving…' : 'Save'}
                </button>
              </span>
            </li>
          )
        return (
          <li key={r.id} class="chat-queue-item" data-busy={waiting ? 'true' : undefined}>
            <span class="chat-meta">{message?.joinRun && canJoin ? 'Starting…' : 'Queued'}</span>
            <span class="chat-queue-text">{text.split('\n')[0]}</span>
            {editable ? (
              <span class="chat-queue-acts">
                {promote ? (
                  <button type="button" class="chat-queue-act" aria-label="Send waiting message now" data-tip="Send now" disabled={waiting || !live}
                    onPointerDown={(e) => e.preventDefault()} onClick={() => change(r, { op: 'promote' }, 'sent', () => announce('Sending to the active turn', 'queue'))}>
                    <SendArrowIcon />
                  </button>
                ) : null}
                <button type="button" class="chat-queue-act" aria-label="Edit waiting message" title="Edit" disabled={waiting || !live} onClick={() => setEditing({ runId: r.id, was: text, text })}>
                  <PencilIcon />
                </button>
                <button type="button" class="chat-queue-act" aria-label="Remove waiting message" title="Remove" disabled={waiting || !live} onPointerDown={(e) => e.preventDefault()} onClick={() => remove(r)}>
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" aria-hidden="true">
                    <path d="M6 6l12 12M18 6L6 18" />
                  </svg>
                </button>
              </span>
            ) : null}
          </li>
        )
      })}
    </ol>
  )
}

function AttachClipIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M21.44 11.05l-9.19 9.19a6 6 0 0 1-8.49-8.49l9.19-9.19a4 4 0 0 1 5.66 5.66l-9.2 9.19a2 2 0 0 1-2.83-2.83l8.49-8.48" />
    </svg>
  )
}

function AttachPlusIcon() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true">
      <path d="M12 5v14M5 12h14" />
    </svg>
  )
}

// The provider's mark (T3 shows the provider's logo in the composer and the
// picker's groups): Claude's spark, Codex's knot, Gemini's star. Our own
// simple glyphs, not the companies' artwork.
export function ProviderMark({ provider = 'claude', size = 16 }) {
  if (provider === 'openai')
    return (
      <svg class="chat-provider-mark" data-provider="openai" width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" aria-hidden="true">
        <path d="M12 3.5 19.4 7.75v8.5L12 20.5l-7.4-4.25v-8.5z" />
        <path d="M12 3.5v8.5l7.4 4.25M12 12l-7.4 4.25" />
      </svg>
    )
  if (provider === 'gemini')
    return (
      <svg class="chat-provider-mark" data-provider="gemini" width={size} height={size} viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
        <path d="M12 2c.6 5.2 4.8 9.4 10 10-5.2.6-9.4 4.8-10 10-.6-5.2-4.8-9.4-10-10 5.2-.6 9.4-4.8 10-10z" />
      </svg>
    )
  return (
    <svg class="chat-provider-mark chat-pick-sparkle" data-provider="claude" width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true">
      <path d="M12 3v18M3 12h18M5.6 5.6l12.8 12.8M18.4 5.6L5.6 18.4" />
    </svg>
  )
}

function ChevronDown() {
  return (
    <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="m6 9 6 6 6-6" />
    </svg>
  )
}

function SendArrowIcon() {
  return (
    <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M12 19V5" />
      <path d="M5 12l7-7 7 7" />
    </svg>
  )
}

function StopSquareIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
      <rect x="3" y="3" width="10" height="10" rx="2" />
    </svg>
  )
}

/**
 * @param {{store: object, threadId: string, socket: object, outbox: object, drafts: object}} props
 */
export function Composer({ store, threadId, socket, outbox, drafts, requestsUi = null, announce = () => {}, caps = null, session = null, onVoice = null }) {
  const thread = useThreadValue(store, threadId, selectThread)
  const runs = useThreadValue(store, threadId, selectRuns)
  const socketState = useSocketState(socket)
  const pending = useOutbox(outbox, threadId)
  // Sent, or may not have been: said once per attempt.
  const heard = useRef(new Map())
  useEffect(() => {
    for (const p of pending) {
      const was = heard.current.get(p.clientId)
      if (was === p.status) continue
      heard.current.set(p.clientId, p.status)
      if (p.status === 'sent' && was) announce('Sent', 'send')
      else if (p.status === 'unknown' || p.status === 'uncertain') announce('The message may not have been sent', 'send')
    }
  }, [pending])
  const closed = useThreadValue(store, threadId, selectClosed)
  const closedRef = useRef(closed)
  closedRef.current = closed
  const request = useThreadValue(store, threadId, selectPending)
  // A question can be answered from any device; an approval or plan only where
  // the hub says this caller may approve (12 T1). Elsewhere typing is a message.
  const answerable = request && (request.kind === 'question' || caps?.approval === 'here') ? request : null
  const capsRef = useRef(caps)
  capsRef.current = caps

  const [text, setText] = useState(() => drafts.get(threadId))
  const uploads = attachmentQueue(socket)
  const attached = useAttachments(uploads, threadId)
  const fileInput = useRef(null)
  const [waiting, setWaiting] = useState(false) // a send waiting for its uploads
  const addFiles = (files) => {
    const list = [...(files ?? [])]
    if (!list.length) return
    const refused = uploads.add(threadId, list)
    const off = uploads.list(threadId).some((a) => a.error === FILES_OFF)
    if (refused.length || off) setError([...refused, ...(off ? [FILES_OFF + ' Remove the file to send.'] : [])].join(' '))
  }
  const [error, setError] = useState('')
  // A refused upload says why where a finger can read it (a tile's tooltip cannot be).
  const failedSeen = useRef(new Set())
  useEffect(() => {
    const fresh = attached.filter((a) => a.status === 'failed' && a.error && a.error !== FILES_OFF && !failedSeen.current.has(a.key))
    for (const a of attached) if (a.status !== 'failed') failedSeen.current.delete(a.key)
    if (!fresh.length) return
    for (const a of fresh) failedSeen.current.add(a.key)
    // Every one that failed, not only the newest (they settle one after another).
    const failed = attached.filter((a) => a.status === 'failed' && a.error && a.error !== FILES_OFF)
    const filesOff = attached.some((a) => a.error === FILES_OFF) ? [FILES_OFF + ' Remove the file to send.'] : []
    setError([...failed.map((a) => `${a.name}: ${a.error}`), ...filesOff].join(' '))
  }, [attached])
  const [stop, setStop] = useState(null) // { at, force, sent } while a stop is under way
  const [picking, setPicking] = useState({}) // field -> value waiting for its ack
  // A pick for the next message only (driver.js): the button was removed
  // (Alex, 2026-12-20: picking a model just changes the chat's); kept so a
  // one-message driver can be wired again without the plumbing.
  const [onceMode, setOnceMode] = useState(false)
  const [onceDriver, setOnceDriver] = useState(null)
  useEffect(() => {
    setOnceMode(false)
    setOnceDriver(null)
  }, [threadId])
  const area = useRef(null)
  const root = useRef(null)
  const guardUntil = useRef(0)
  const recallAt = useRef(-1)
  const stopRef = useRef(null)
  stopRef.current = stop

  const status = thread?.status ?? ''
  const active = ACTIVE.has(status)
  const online = socketState === 'open'
  const offline = thread?.offline === true

  // Text put back from outside (a refused send) arrives through the drafts.
  useEffect(
    () =>
      drafts.subscribe(threadId, (next, reason) => {
        setText(next)
        if (reason) setError(reason)
      }),
    [drafts, threadId],
  )

  // The text area grows with its content, up to 40% of the view (4 lines on a phone, composer.css).
  // On a phone the pill is one row while the text is short; past about 1.5
  // lines it expands: the text on top, the controls in a row under it (T3,
  // 18-mobile 18.5). It stays expanded until the field is empty.
  const [expanded, setExpanded] = useState(false)
  useLayoutEffect(() => {
    const el = area.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, Math.round(window.innerHeight * 0.4))}px`
    if (!text) setExpanded(false)
    else if (!expanded) {
      const cs = getComputedStyle(el)
      const lh = parseFloat(cs.lineHeight) || 22
      const inner = el.scrollHeight - (parseFloat(cs.paddingTop) || 0) - (parseFloat(cs.paddingBottom) || 0)
      if (text.includes('\n') || inner > lh * 1.5) setExpanded(true)
    }
  }, [text])
  // Files the page hands over (upload.js: a paste outside the text box, a drop
  // beside the chat, the attach button) are attachments too.
  useEffect(() => {
    const host = root.current?.closest('.chat-host')
    if (!host) return
    const take = (e) => {
      if (!can('attachments') || !e.detail?.files?.length) return
      e.detail.taken = true
      addFiles(e.detail.files)
    }
    host.addEventListener('papaya:chat-files', take)
    return () => host.removeEventListener('papaya:chat-files', take)
  }, [threadId, caps?.attachments])
  // Files dropped anywhere on the chat are attachments (T3), when the hub takes them.
  useEffect(() => {
    const chat = root.current?.closest('.chat')
    if (!chat) return
    const over = (e) => {
      if (!can('attachments') || ![...(e.dataTransfer?.types ?? [])].includes('Files')) return
      e.preventDefault()
      chat.dataset.dropping = 'true'
    }
    const leave = (e) => {
      if (!chat.contains(e.relatedTarget)) delete chat.dataset.dropping
    }
    const drop = (e) => {
      delete chat.dataset.dropping
      if (!can('attachments') || !e.dataTransfer?.files?.length) return
      e.preventDefault()
      e.stopPropagation()
      addFiles(e.dataTransfer.files)
    }
    chat.addEventListener('dragover', over)
    chat.addEventListener('dragleave', leave)
    chat.addEventListener('drop', drop)
    return () => {
      chat.removeEventListener('dragover', over)
      chat.removeEventListener('dragleave', leave)
      chat.removeEventListener('drop', drop)
    }
  }, [threadId, caps?.attachments])
  // On a touch screen a tap on the feed puts the keyboard away (T3, 18.5).
  useEffect(() => {
    const feed = root.current?.closest('.chat')?.querySelector('.chat-scroll')
    if (!feed) return
    const away = (e) => {
      if (e.pointerType === 'touch' && document.activeElement === area.current && !e.target.closest('button, a, input, textarea, select')) area.current?.blur()
    }
    feed.addEventListener('pointerdown', away)
    return () => feed.removeEventListener('pointerdown', away)
  }, [threadId])
  // The chat's settings sheet on a phone: the model (by provider) and the mode.
  const [settingsOpen, setSettingsOpen] = useState(false)
  const settingsOpener = useRef(null) // focus goes back here when the sheet closes (Sol)

  useEffect(
    () =>
      installComposerFocus({
        getComposer: () => area.current,
        isActive: () => root.current?.closest('.chat-host')?.dataset.active !== 'false',
      }),
    [],
  )

  // The stop lands when the thread stops being active.
  useEffect(() => {
    if (!active && stop) {
      setStop(null)
      guardUntil.current = Date.now() + STOP_GUARD_MS
    }
  }, [active])
  // A stop someone else started (another device, an agent) shows the same stages.
  // Leaving stopping for another active status ends the stage too: the queued
  // message started, or a Force stop did not take (its process had already
  // ended; the hub puts the thread back to running), so Stop is offered again.
  const wasStatus = useRef(status)
  useEffect(() => {
    const before = wasStatus.current
    wasStatus.current = status
    if (status === 'stopping' && !stop) setStop({ at: Date.now(), next: Date.now() + FORCE_AFTER_MS, force: false })
    else if (before === 'stopping' && status !== 'stopping' && active && stop) {
      setStop(null)
      guardUntil.current = Date.now() + STOP_GUARD_MS
    }
  }, [status])
  useEffect(() => {
    if (!stop || stop.force || stop.held) return
    const t = setTimeout(() => setStop((s) => (s ? { ...s, force: true } : s)), Math.max(0, stop.next - Date.now()))
    return () => clearTimeout(t)
  }, [stop])

  // The message being replied to (reply/): picked in the timeline.
  const [replying, setReplying] = useState(() => replies.get(threadId))
  useEffect(() => {
    const sync = () => setReplying(replies.get(threadId))
    sync()
    return replies.subscribe(threadId, sync)
  }, [threadId])

  const onInput = (e) => {
    const v = e.currentTarget.value
    setText(v)
    drafts.set(threadId, v)
    recallAt.current = -1
  }

  const onVoiceTranscript = (spoken) => {
    const el = area.current
    const start = el ? el.selectionStart : text.length
    const end = el ? el.selectionEnd : text.length
    const next = insertTranscript(text, start, end, spoken)
    setText(next.text)
    drafts.set(threadId, next.text)
    recallAt.current = -1
    requestAnimationFrame(() => {
      if (!area.current) return
      area.current.setSelectionRange(next.caret, next.caret)
    })
  }

  const send = (later = false) => {
    if (closed || Date.now() < guardUntil.current) return
    const value = text.replace(/\s+$/, '')
    const withFiles = attached.length > 0 && !answerable
    if (!value.trim() && !withFiles) return
    setError('')
    // Attachments (T3): a failed one blocks the send; running ones are waited for.
    if (withFiles) {
      const state = sendState(attached)
      if (state === 'blocked') {
        setError(blockedWords(uploads.list(threadId)))
        return
      }
      if (state === 'wait') {
        if (waiting) return
        setWaiting(true)
        uploads.settled(threadId).then(() => {
          setWaiting(false)
          if (sendState(uploads.list(threadId)) === 'blocked') setError(blockedWords(uploads.list(threadId)))
          else if (value.trim() || uploads.list(threadId).length) sendNow(value, uploads.take(threadId)) // not when all were removed meanwhile
        })
        return
      }
      sendNow(value, uploads.take(threadId))
      return
    }
    // A reply while a request waits answers it (04 4.7): an approval or a plan
    // is declined with the text as feedback; a question takes it as the answer.
    // One to a message they picked is about that message, not the request.
    if (answerable && requestsUi && !replies.get(threadId)) {
      const request = answerable
      setText('')
      drafts.clear(threadId)
      const done =
        request.kind === 'question' ? requestsUi.typeAnswer(request, value) : requestsUi.decide(request, 'deny', value)
      // Refused: the words come back; the reason shows on the card and the banner.
      done.then((ok) => {
        if (!ok && request.kind !== 'question') drafts.restore(threadId, value)
      })
      return
    }
    sendNow(value, [], later)
  }
  function sendNow(value, refs, later = false) {
    outbox.send(threadId, value, refs, onceDriver, replies.get(threadId), later)
    replies.set(threadId, null)
    if (onceDriver) {
      setOnceDriver(null)
      setOnceMode(false)
    }
    announce(later ? 'Queued' : 'Sending', 'send')
    setText('')
    drafts.clear(threadId)
    recallAt.current = -1
    // On a touch screen the keyboard goes down after a send (T3, 18.5).
    if (coarse()) area.current?.blur()
  }

  const requestStop = (force) => {
    if (closedRef.current || !ACTIVE.has(store.selectThread(threadId)?.status)) return
    const cur = stopRef.current
    if (cur && !(force && cur.force)) return
    const now = Date.now()
    setStop({ at: cur?.at ?? now, next: now + FORCE_AFTER_MS, force: false })
    setError('')
    socket.send({ type: 'run.interrupt', threadId, ...(force ? { force: true } : {}) }).catch((err) => {
      if (err?.code === 'unknown') {
        setError('The stop may not have arrived. Use Force stop if the agent keeps working.')
        setStop((s) => (s ? { ...s, force: true } : s))
        return
      }
      setError(`Could not stop: ${err?.ack?.error || err?.message || err?.code}`)
      // A Force stop refused while the thread is still stopping (its process
      // did not confirm the end; a second one sends nothing): the stage stays,
      // with its timer, and offers nothing more.
      if (force && store.selectThread(threadId)?.status === 'stopping') setStop((s) => (s ? { ...s, force: false, held: true } : s))
      else setStop(null)
    })
  }

  const change = (field, value) => {
    if (closedRef.current) return
    setPicking((p) => ({ ...p, [field]: value }))
    setError('')
    socket.send({ type: 'thread.set', threadId, [field]: value }).then(
      () => setPicking((p) => ({ ...p, [field]: undefined })),
      (err) => {
        setPicking((p) => ({ ...p, [field]: undefined }))
        setError(
          err?.code === 'unknown'
            ? 'The change may not have arrived. Check the picker once it is connected.'
            : `Could not change it: ${err?.ack?.error || err?.message || err?.code}`,
        )
      },
    )
  }

  const selectModel = ({ agent: nextAgent, account: nextAccount, model: nextModel, effort: nextEffort }) => {
    if (closedRef.current) return
    if (onceMode) {
      setOnceDriver(driverFor(thread, { agent: nextAgent, account: nextAccount, model: nextModel, effort: nextEffort }))
      return
    }
    const curAgent = thread?.agent || 'claude'
    const curAccount = thread?.account || ''
    const isCross = nextAgent !== curAgent || (nextAccount || '') !== curAccount
    const clearingSwitch = !isCross && !!thread?.switchAgent
    const cmd = { type: 'thread.set', threadId, model: nextModel }
    if (nextEffort || thread?.effort || isCross) cmd.effort = nextEffort || ''
    if (isCross || clearingSwitch) {
      cmd.agent = nextAgent
      cmd.account = nextAccount || ''
    }
    setPicking((p) => ({ ...p, model: nextModel, effort: nextEffort }))
    setError('')
    // Resolves to false when it was refused: the picker closes, so the reason
    // under it can be read.
    return socket.send(cmd).then(
      () => setPicking((p) => ({ ...p, model: undefined, effort: undefined })),
      (err) => {
        setPicking((p) => ({ ...p, model: undefined, effort: undefined }))
        setError(
          err?.code === 'unknown'
            ? 'The change may not have arrived. Check the picker once it is connected.'
            : `Could not change it: ${err?.ack?.error || err?.message || err?.code}`,
        )
        return false
      },
    )
  }

  // Full access needs an approving session (12 T1). Why this device cannot, in the list:
  const FULL_NEEDS = { confirm: 'needs Confirm it is you', enrol: 'needs this device enrolled', paused: 'approvals paused', other_device: 'from an enrolled device' }
  // Full access needs an approving session (12 T1). Chosen without one, it
  // is not sent: the composer offers Confirm it is you (or says what else is
  // needed) and switches once the new hello says approving is on here.
  const [wantFull, setWantFull] = useState(false)
  const approvingHere = !caps?.approval || caps.approval === 'here'
  const pickMode = (value) => {
    if (value === 'full' && !approvingHere) {
      setWantFull(true)
      return
    }
    setWantFull(false)
    change('permMode', value)
  }
  useEffect(() => {
    if (wantFull && caps?.approval === 'here') {
      setWantFull(false)
      change('permMode', 'full')
    }
  }, [caps?.approval])

  const recall = () => {
    const mine = store
      .selectTimeline(threadId)
      .filter((e) => e.type === 'user_message' && (!e.payload?.sender || e.payload.sender.kind === 'human'))
    if (!mine.length) return false
    const next = recallAt.current < 0 ? mine.length - 1 : Math.max(0, recallAt.current - 1)
    recallAt.current = next
    const value = String(mine[next].payload?.text ?? '')
    setText(value)
    drafts.set(threadId, value)
    requestAnimationFrame(() => area.current?.setSelectionRange(value.length, value.length))
    return true
  }

  const onKeyDown = (e) => {
    if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return
    if (e.key === 'Escape' && replies.get(threadId)) {
      e.preventDefault()
      replies.set(threadId, null)
      return
    }
    if (matches(e, 'send') && !coarse()) {
      e.preventDefault()
      send()
      return
    }
    if (matches(e, 'recall') && (text === '' || recallAt.current >= 0) && area.current?.selectionStart === 0) {
      if (recall()) e.preventDefault()
    }
  }

  // Keys for the request waiting now (04 4.7): Enter allows or approves,
  // Esc denies (a held Esc does not repeat), 1 to 9 pick a question's option.
  // They act only when the composer is empty and focus is in it or on nothing
  // that takes keys; a focused button keeps Enter and Space for itself.
  const requestRef = useRef(request)
  requestRef.current = request
  useEffect(() => {
    const onKey = (e) => {
      const req = requestRef.current
      if (!req || !requestsUi || closedRef.current || e.defaultPrevented || e.isComposing) return
      // An open dialog anywhere (Settings, Devices, the palette) takes the keys.
      if (document.querySelector('[data-modal], [role="dialog"][aria-modal="true"]')) return
      if (root.current?.closest('.chat-host')?.dataset.active === 'false') return
      if (e.metaKey || e.ctrlKey || e.altKey) return
      const target = e.target
      const inComposer = target === area.current
      if (!inComposer && (editable(target) || target?.closest?.('button, a, [role="button"], [role="dialog"], .term-host'))) return
      if (inComposer && area.current.value !== '') return
      const st = requestsUi.responder.state(req.id)
      if (st?.phase === 'sending') return
      if (req.kind !== 'question' && capsRef.current?.approval !== 'here') return
      if (req.kind === 'question') {
        if (DIGIT.test(e.key)) {
          e.preventDefault()
          requestsUi.pick(req, Number(e.key) - 1)
        } else if (matches(e, 'allow') && !e.repeat) {
          e.preventDefault()
          requestsUi.confirm(req)
        }
        return
      }
      if (matches(e, 'allow') && !e.repeat) {
        e.preventDefault()
        requestsUi.decide(req, 'allow')
      } else if (matches(e, 'deny') && !e.repeat && req.kind !== 'plan') {
        e.preventDefault()
        requestsUi.decide(req, 'deny')
      }
    }
    document.addEventListener('keydown', onKey, true)
    return () => document.removeEventListener('keydown', onKey, true)
  }, [requestsUi])

  const toggleModelPicker = useRef(null)
  const [accounts, setAccounts] = useState([])
  useEffect(() => {
    let live = true
    fetchAccounts().then((list) => {
      if (live) setAccounts(list)
    })
    return () => {
      live = false
    }
  }, [threadId])

  // Shortcuts that work anywhere in this chat.
  useEffect(() => {
    const onKey = (e) => {
      if (root.current?.closest('.chat-host')?.dataset.active === 'false') return
      if (closedRef.current) return
      // An open dialog (Settings, Devices) takes the keys, shortcuts included.
      if (document.querySelector('[data-modal], [role="dialog"][aria-modal="true"]')) return
      if (matches(e, 'stop') && ACTIVE.has(store.selectThread(threadId)?.status)) {
        e.preventDefault()
        requestStopRef.current(stopRef.current?.force === true)
      } else if (matches(e, 'model')) {
        e.preventDefault()
        if (toggleModelPicker.current) toggleModelPicker.current()
        else root.current?.querySelector('.chat-pick-model')?.focus()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [threadId])
  const requestStopRef = useRef(requestStop)
  requestStopRef.current = requestStop

  const keepFocus = (e) => e.preventDefault() // buttons beside the text do not take its caret (14.6)

  const unknownCount = closed ? 0 : pending.filter((p) => p.status === 'unknown' || p.status === 'checking' || p.status === 'uncertain').length
  const can = (name) => socket.can?.(name) === true
  const live = online && !closed // controls that send commands
  const switchPending = !!thread?.switchAgent && !thread?.switchFor
  // The picker shows the chat's default: a pending switch the person chose,
  // else the default kept while one message's own model answers (homeAgent),
  // else the loaded engine.
  const chosen = thread?.switchAgent && !thread?.switchFor
  const home = !chosen && thread?.homeAgent
  const activeAgent = (chosen ? thread.switchAgent : home ? thread.homeAgent : thread?.agent) || 'claude'
  const activeAccount = chosen ? thread?.switchAccount || '' : home ? thread?.homeAccount || '' : thread?.account || ''
  const model = picking.model ?? (chosen ? thread?.switchModel || '' : home ? thread?.homeModel || '' : thread?.model || '')
  const effort = picking.effort ?? (chosen ? thread?.switchEffort || '' : home ? thread?.homeEffort || '' : thread?.effort || '')
  const permMode = picking.permMode ?? thread?.permMode ?? 'supervised'
  // A chat that has just closed has no thread record any more: what it showed stays, disabled.
  const modePickerWas = useRef(false)
  if (thread) modePickerWas.current = showsPermPicker(thread.permMode)
  const modePicker = modePickerWas.current
  const availModels = thread?.models?.length ? thread.models : (caps?.models ?? [])
  const machineName = thread?.machineName || ''
  const instances = conductorInstances(thread, providerInstances({
    providers: caps?.providers ?? null,
    accounts,
    machine: machineName,
    fallbackModels: availModels,
    currentModel: model,
    currentAgent: activeAgent,
    currentAccount: activeAccount,
  }))
  const groups = modelGroups(availModels, model, caps?.providers ?? null, activeAgent, machineName)
  const provider = currentProvider(availModels, model, caps?.providers ?? null, activeAgent, machineName)
  const activeInst = instances.find((i) => i.driver === activeAgent && i.account === activeAccount) || instances.find((i) => i.driver === activeAgent) || instances[0]
  const resolved = resolveCatalogModel(activeInst, model, effort)
  const effectiveModelId = resolved.match?.id || model
  const effectiveEffInput = effort || resolved.inferredEffort
  const effortState = modelEfforts(activeInst ? [activeInst] : groups, effectiveModelId, effectiveEffInput)
  const refreshProviders = () => {
    fetch('/api/chat/providers/refresh', { method: 'POST', credentials: 'same-origin' }).catch(() => {})
    fetchAccounts().then((list) => setAccounts(list))
  }
  const modelLabel =
    model && model !== 'default'
      ? resolved.match?.id === model
        ? resolved.match.label
        : activeInst?.provider === 'claude' && /^claude-/i.test(model)
          ? modelName(model)
          : resolved.match?.label || modelName(model)
      : activeInst?.models?.find((m) => m.isDefault)?.label || 'Default'
  const stopping = stop !== null || status === 'stopping'
  const name = thread ? chatTitle(thread) : 'New chat'

  const canJoin = can('steer') && (status === 'running' || status === 'starting') && !stopping && !request &&
    !thread?.switchAgent && !thread?.homeAgent && !thread?.payer && ['codex', 'claude'].includes(activeAgent)
  const followUp = canJoin && !onceDriver && !attached.length
  let placeholder = followUp ? 'Add a message while working' : 'Ask anything'
  if (request?.kind === 'question') placeholder = 'Type your own answer, or leave this blank to use the selected option'
  else if (answerable) placeholder = 'Send a message to decline and redirect the agent'
  // What the main button does now.
  const primary = answerable ? (answerable.kind === 'question' ? 'Answer' : answerable.kind === 'plan' ? 'Keep planning' : 'Decline') : active && !followUp ? 'Queue' : 'Send'

  return (
    <div class="chat-composer-area" ref={root}>
      {/* Banners in a fixed order: the machine, the connection, a waiting request, the limit, unknown sends, errors. */}
      <div class="chat-banners">
        {offline ? (
          <p class="chat-banner chat-banner-muted" role="status">
            {threadMachineName(thread) || 'The machine'} is offline. Messages wait until it is back.
          </p>
        ) : null}
        {/* Not connected: said once, in the header (14.3). */}
        {/* Then what needs the person: the waiting request. */}
        <RequestBanner store={store} threadId={threadId} ui={requestsUi} takeDraft={() => drafts.take(threadId)} approval={caps?.approval ?? null} session={session} />
        {status === 'limited' ? (
          <p class="chat-banner chat-banner-warn" role="status">
            Usage limit reached{thread?.limitResetAt ? ` · resets at ${clockTime(thread.limitResetAt)}` : ''}
          </p>
        ) : null}
        {unknownCount ? (
          <p class="chat-banner chat-banner-warn" role="alert">
            {unknownCount === 1 ? 'A message' : `${unknownCount} messages`} may not have been sent. Check the thread before sending again.
          </p>
        ) : null}
        {error ? (
          <p class="chat-banner chat-banner-error" role="alert">
            <span>{error}</span>
            <button type="button" class="chat-banner-close" aria-label="Dismiss" onPointerDown={keepFocus} onClick={() => setError('')}>
              ×
            </button>
          </p>
        ) : null}
      </div>
      <Queue
        store={store}
        threadId={threadId}
        runs={runs}
        socket={socket}
        editable={can('queueEdit')}
        canJoin={canJoin}
        live={live}
        announce={announce}
        onError={setError}
        onLost={(words) => {
          // In front of anything typed since, like a message that was refused.
          drafts.restore(threadId, words)
          setError('That message went to the agent before your change was saved. Your new wording is in the box below.')
        }}
      />
      {/* Over the box, not in it: on a phone the box is one tight row. */}
      {replying ? <ReplyQuote quote={replying} agent={agentWord(thread?.agent)} thumb={<ReplyThumb file={replying.file} />} onClear={() => replies.set(threadId, null)} /> : null}
      <form
        class="chat-composer"
        data-expanded={expanded ? 'true' : 'false'}
        onSubmit={(e) => {
          e.preventDefault()
          send()
        }}
      >
        <AttachmentStrip
          items={attached}
          onRemove={(k) => uploads.remove(threadId, k)}
          onRetry={(k) => uploads.retry(threadId, k)}
          onAgain={(a) => {
            // From the kept blob; without it (after a reload) the image is picked again.
            if (uploads.reupload(threadId, a.key)) return
            uploads.remove(threadId, a.key)
            fileInput.current?.click()
          }}
        />
        {waiting ? (
          <p class="chat-meta chat-attach-waiting" role="status">
            Sending once the attachments are uploaded…
          </p>
        ) : null}
        <textarea
          ref={area}
          onPaste={(e) => {
            // A pasted image or file is an attachment (T3), when the hub takes them.
            const files = [...(e.clipboardData?.files ?? [])]
            if (files.length && can('attachments')) {
              e.preventDefault()
              addFiles(files)
            }
          }}
          class="chat-input"
          rows={1}
          value={text}
          placeholder={placeholder}
          aria-label={`Message ${name}`}
          disabled={closed !== null}
          onInput={onInput}
          onKeyDown={onKeyDown}
          data-composer=""
        />
        {wantFull && !approvingHere ? (
          <div class="chat-full-need" role="status">
            <span class="chat-meta">Full access needs this device to approve.</span>
            <ApprovalGate approval={caps.approval} session={session} compact={caps.approval === 'confirm' || caps.approval === 'enrol'} />
            <button type="button" class="chat-btn" onClick={() => setWantFull(false)}>
              Not now
            </button>
          </div>
        ) : null}
        <div class="chat-composer-bar">
          {/* Left, after +: the model (and on desktop the mode), as the owner asked; nothing centred. */}
          <span class="chat-composer-left">
            <button
              type="button"
              class="chat-comp-icon chat-comp-attach"
              disabled={closed !== null}
              data-off={can('attachments') ? undefined : 'true'}
              aria-label={can('attachments') ? 'Attach file' : 'Attach file (not switched on yet)'}
              data-tip={can('attachments') ? 'Attach file' : 'Attachments are not available yet'}
              onPointerDown={keepFocus}
              onClick={() => {
                // Not switched on by the hub yet: a tap says so (on a phone a tooltip is never seen).
                if (!can('attachments')) setError('Attaching files to a chat is not switched on yet on this Papaya. For now, attach the file in a terminal on that machine and give the agent its path.')
                // The browser's own picker: on an iPhone it offers Photo Library, Take Photo, Choose File.
                else fileInput.current?.click()
              }}
            >
              <span class="chat-attach-clip">
                <AttachClipIcon />
              </span>
              <span class="chat-attach-plus">
                <AttachPlusIcon />
              </span>
            </button>
            {/* Phone: the provider's mark (and the model's name once expanded) opens the chat's settings sheet. */}
            <button
              type="button"
              class="chat-model-btn"
              aria-label={`Model: ${modelLabel}. Chat settings`}
              aria-haspopup="dialog"
              disabled={!live}
              ref={settingsOpener}
              onPointerDown={keepFocus}
              onClick={() => setSettingsOpen(true)}
            >
              <ProviderMark provider={provider} />
              <span class="chat-model-name">{modelLabel}</span>
              <ChevronDown />
            </button>
            <span class="chat-pick chat-pick-model-wrap">
              <ModelPicker
                instances={instances}
                usage={caps?.usage ?? null}
                machine={machineName}
                agent={activeAgent}
                account={activeAccount}
                model={model}
                effort={effort}
                switchPending={switchPending}
                disabled={!live || picking.model !== undefined || picking.effort !== undefined}
                placement="top"
                onOpen={refreshProviders}
                onSelect={selectModel}
                keepFocus={keepFocus}
                toggleRef={toggleModelPicker}
              />
              <UsageMeter summary={summarize(limitsFor(caps?.usage, usageKey({ account: activeAccount, driver: activeAgent }, machineName)))} class="chat-composer-usage" />
            </span>
            {modePicker ? (
              <label class="chat-pick chat-pick-mode-wrap">
                <span class="chat-sr">Permission mode</span>
                <select
                  class="chat-pick-mode"
                  value={permMode}
                  disabled={!live || picking.permMode !== undefined}
                  data-tip="Permission mode"
                  onChange={(e) => pickMode(e.currentTarget.value)}
                >
                  {permModes(can, thread?.permMode).map(([v, label]) => (
                    <option key={v} value={v}>
                      {v === 'full' && !approvingHere ? `${label} · ${FULL_NEEDS[caps?.approval] ?? FULL_NEEDS.other_device}` : label}
                    </option>
                  ))}
                </select>
              </label>
            ) : null}
          </span>
          <span class="chat-composer-right">
            <VoiceButton
              threadId={threadId}
              disabled={closed !== null}
              keepFocus={keepFocus}
              onTranscript={onVoiceTranscript}
              onError={setError}
              onNotice={(msg) => announce(msg, 'voice')}
            />
            <span class="chat-composer-actions">
              {followUp && text.trim() && !closed ? (
                <button type="button" class="chat-btn chat-send-later" aria-label="Queue for later" data-tip="Send after this turn" onPointerDown={keepFocus} onClick={() => send(true)}>
                  <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true">
                    <circle cx="12" cy="12" r="9" /><path d="M12 7v5l3 2" />
                  </svg>
                </button>
              ) : null}
              {active && !closed ? (
                stopping ? (
                  <button
                    type="button"
                    class={stop?.force ? 'chat-btn chat-btn-danger' : 'chat-btn'}
                    disabled={!stop?.force}
                    data-tip={stop?.force ? 'Force stop' : 'Stopping'}
                    data-tip-key="stop"
                    onPointerDown={keepFocus}
                    onClick={() => requestStop(true)}
                  >
                    {stop?.force ? 'Force stop' : <>Stopping… {stop ? <Elapsed since={stop.at} /> : null}</>}
                  </button>
                ) : (
                  <button type="button" class="chat-btn chat-stop-circle" data-tip="Stop" data-tip-key="stop" onPointerDown={keepFocus} onClick={() => requestStop(false)}>
                    <StopSquareIcon />
                    <span class="chat-sr">Stop</span>
                  </button>
                )
              ) : null}
              {!active || text.trim() || attached.length ? (
                <button
                  type="submit"
                  class={answerable ? 'chat-btn chat-btn-primary chat-send-answer' : 'chat-btn chat-btn-primary chat-send-circle'}
                  aria-label={answerable ? primary : undefined}
                  disabled={(!text.trim() && !(attached.length && !answerable)) || closed !== null || waiting}
                  data-tip={answerable ? `${primary}, with what you typed` : followUp ? 'Send into the current turn' : active ? 'Queue: sent when the agent finishes' : 'Send'}
                  data-tip-key="send"
                  onPointerDown={keepFocus}
                >
                  {answerable ? (
                    <>
                      {/* Desktop: the word; a phone: the arrow (T3: the placeholder says it declines). */}
                      <span class="chat-send-word">{primary}</span>
                      <span class="chat-send-arrow" aria-hidden="true">
                        <SendArrowIcon />
                      </span>
                    </>
                  ) : (
                    <>
                      <SendArrowIcon />
                      <span class="chat-sr">{primary}</span>
                    </>
                  )}
                </button>
              ) : null}
            </span>
          </span>
        </div>
      </form>
      {/* Outside the form, as T3's: mobile browsers deliver its change event reliably. */}
      <input
        ref={fileInput}
        type="file"
        multiple
        accept={pickerAccept(limitsFrom(caps))}
        class="chat-sr"
        tabIndex={-1}
        aria-hidden="true"
        onChange={(e) => {
          addFiles(e.currentTarget.files)
          e.currentTarget.value = ''
        }}
      />
      {settingsOpen
        ? createPortal(
            <Sheet
              open={settingsOpen}
              onClose={() => setSettingsOpen(false)}
              title="Chat settings"
              opener={settingsOpener}
              detent={0.7}
              action={{ label: 'Done', onSelect: () => setSettingsOpen(false) }}
            >
              <div class="chat-settings">
                {effortState.efforts.length > 0 ? (
                  <>
                    <h3 class="chat-settings-label">Effort</h3>
                    <div class="chat-settings-efforts" role="radiogroup" aria-label="Effort">
                      {effortState.efforts.map((ef) => (
                        <button
                          key={ef}
                          type="button"
                          role="radio"
                          aria-checked={effortState.value === ef ? 'true' : 'false'}
                          class={`chat-btn chat-settings-effort-btn${effortState.value === ef ? ' is-on' : ''}`}
                          disabled={picking.effort !== undefined}
                          onClick={() =>
                            selectModel({
                              agent: activeAgent,
                              account: activeAccount,
                              model: model || activeInst?.models?.find((m) => m.isDefault)?.id || '',
                              effort: ef,
                            })
                          }
                        >
                          {effortLabel(ef)}
                        </button>
                      ))}
                    </div>
                  </>
                ) : null}
                <h3 class="chat-settings-label">Model</h3>
                {instances.map((inst) => (
                  <section key={inst.key} class="chat-settings-group" data-provider={inst.provider}>
                    <h4 class="chat-settings-provider">
                      <ProviderMark provider={inst.provider} size={15} />
                      <span>{inst.label}</span>
                      {inst.ready === false && inst.reason ? <span class="chat-meta"> · {inst.reason}</span> : null}
                    </h4>
                    {inst.models.length > 0 ? (
                      <ul class="chat-settings-list" role="radiogroup" aria-label={`${inst.label} models`}>
                        {inst.models.map((m) => {
                          const isCur = activeInst?.key === inst.key && resolved.match?.id === m.id
                          return (
                            <li key={m.id}>
                              <button
                                type="button"
                                role="radio"
                                aria-checked={isCur ? 'true' : 'false'}
                                class="chat-settings-row"
                                disabled={inst.ready === false || picking.model !== undefined}
                                onClick={() => {
                                  const nextEff = m.efforts?.length
                                    ? effort && m.efforts.includes(effort)
                                      ? effort
                                      : m.defaultEffort || m.efforts[0]
                                    : ''
                                  selectModel({ agent: inst.driver, account: inst.account, model: m.id, effort: nextEff })
                                }}
                              >
                                <span>{m.label}</span>
                                {isCur ? <span class="chat-settings-check" aria-hidden="true">✓</span> : null}
                              </button>
                            </li>
                          )
                        })}
                      </ul>
                    ) : (
                      <p class="chat-meta">{inst.ready === false && inst.reason ? inst.reason : 'No models reported yet.'}</p>
                    )}
                  </section>
                ))}
                {modePicker ? (
                  <>
                    <h3 class="chat-settings-label">Permissions</h3>
                    <ul class="chat-settings-list" role="radiogroup" aria-label="Permission mode">
                      {permModes(can, thread?.permMode).map(([v, name]) => (
                        <li key={v}>
                          <button
                            type="button"
                            role="radio"
                            aria-checked={permMode === v ? 'true' : 'false'}
                            class="chat-settings-row"
                            disabled={picking.permMode !== undefined}
                            onClick={() => {
                              pickMode(v)
                              // Full access that this device cannot approve: the composer says what is needed.
                              if (v === 'full' && !approvingHere) setSettingsOpen(false)
                            }}
                          >
                            <span>
                              {name}
                              {v === 'full' && !approvingHere ? <span class="chat-settings-need"> · {FULL_NEEDS[caps?.approval] ?? FULL_NEEDS.other_device}</span> : null}
                            </span>
                            {permMode === v ? <span class="chat-settings-check" aria-hidden="true">✓</span> : null}
                          </button>
                        </li>
                      ))}
                    </ul>
                  </>
                ) : null}
                <ul class="chat-settings-list chat-settings-more">
                  <li>
                    <button
                      type="button"
                      class="chat-settings-row"
                      onClick={() => {
                        setSettingsOpen(false)
                        openThemeSheetLazy((msg) => setError(msg))
                      }}
                    >
                      <span>Appearance</span>
                      <span class="chat-settings-chevron" aria-hidden="true">
                        ›
                      </span>
                    </button>
                  </li>
                </ul>
              </div>
            </Sheet>,
            document.body,
          )
        : null}
    </div>
  )
}
