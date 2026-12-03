// The composer (package U4), pilot scope from 12: send, queue (a message
// sent while the agent works waits behind it), stop and force stop, drafts,
// the model and permission pickers. Steering, the effort picker and
// attachments come after the pilot (attachments wait for the hub side).
//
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
import { threadMachineName } from '../machineName.js'
import { insertTranscript } from './voiceInsert.js'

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

function Queue({ store, threadId, runs }) {
  const queued = runs.filter((r) => r.status === 'queued').sort((a, b) => (a.queuePos ?? 0) - (b.queuePos ?? 0))
  if (!queued.length) return null
  return (
    <ol class="chat-queue" aria-label="Queued messages">
      {queued.map((r) => {
        const text = store.selectEntry(threadId, r.userItemId)?.payload?.text ?? ''
        return (
          <li key={r.id} class="chat-queue-item">
            <span class="chat-meta">Queued</span>
            <span class="chat-queue-text">{text.split('\n')[0]}</span>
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

function SparkleIcon() {
  return (
    <svg class="chat-pick-sparkle" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true">
      <path d="M12 3v18M3 12h18M5.6 5.6l12.8 12.8M18.4 5.6L5.6 18.4" />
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
  const [error, setError] = useState('')
  const [stop, setStop] = useState(null) // { at, force, sent } while a stop is under way
  const [picking, setPicking] = useState({}) // field -> value waiting for its ack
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

  // The text area grows with its content, up to 40% of the view.
  useLayoutEffect(() => {
    const el = area.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, Math.round(window.innerHeight * 0.4))}px`
  }, [text])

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

  const send = () => {
    if (closed || Date.now() < guardUntil.current) return
    const value = text.replace(/\s+$/, '')
    if (!value.trim()) return
    setError('')
    // A reply while a request waits answers it (04 4.7): an approval or a plan
    // is declined with the text as feedback; a question takes it as the answer.
    if (answerable && requestsUi) {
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
    outbox.send(threadId, value)
    announce(active ? 'Queued' : 'Sending', 'send')
    setText('')
    drafts.clear(threadId)
    recallAt.current = -1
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
        root.current?.querySelector('.chat-pick-model')?.focus()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [threadId])
  const requestStopRef = useRef(requestStop)
  requestStopRef.current = requestStop

  const keepFocus = (e) => e.preventDefault() // buttons beside the text do not take its caret (14.6)

  const notConnected = useDelayed(online ? null : 'Not connected')
  const unknownCount = closed ? 0 : pending.filter((p) => p.status === 'unknown' || p.status === 'checking' || p.status === 'uncertain').length
  const can = (name) => socket.can?.(name) === true
  const live = online && !closed // controls that send commands
  const model = picking.model ?? thread?.model ?? ''
  const permMode = picking.permMode ?? thread?.permMode ?? 'supervised'
  const stopping = stop !== null || status === 'stopping'
  const name = thread ? chatTitle(thread) : 'New chat'

  let placeholder = 'Ask anything'
  if (request?.kind === 'question') placeholder = 'Type your own answer, or leave this blank to use the selected option'
  else if (answerable) placeholder = 'Send a message to decline and redirect the agent'
  // What the main button does now.
  const primary = answerable ? (answerable.kind === 'question' ? 'Answer' : answerable.kind === 'plan' ? 'Keep planning' : 'Decline') : active ? 'Queue' : 'Send'

  return (
    <div class="chat-composer-area" ref={root}>
      {/* Banners in a fixed order: the machine, the connection, a waiting request, the limit, unknown sends, errors. */}
      <div class="chat-banners">
        {offline ? (
          <p class="chat-banner chat-banner-muted" role="status">
            {threadMachineName(thread) || 'The machine'} is offline. Messages wait until it is back.
          </p>
        ) : null}
        {notConnected ? (
          <p class="chat-banner chat-banner-muted" role="status">
            Not connected. Sending works again once it is.
          </p>
        ) : null}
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
      <Queue store={store} threadId={threadId} runs={runs} />
      <form
        class="chat-composer"
        onSubmit={(e) => {
          e.preventDefault()
          send()
        }}
      >
        <textarea
          ref={area}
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
          <span class="chat-composer-left">
            <button
              type="button"
              class="chat-comp-icon chat-comp-attach"
              disabled={!can('attachments') || closed !== null}
              aria-label="Attach file"
              data-tip={can('attachments') ? 'Attach file' : 'Attachments are not available yet'}
              onPointerDown={keepFocus}
            >
              <span class="chat-attach-clip">
                <AttachClipIcon />
              </span>
              <span class="chat-attach-plus">
                <AttachPlusIcon />
              </span>
            </button>
          </span>
          <span class="chat-composer-right">
            <label class="chat-pick chat-pick-model-wrap">
              <span class="chat-sr">Model</span>
              <SparkleIcon />
              <select
                class="chat-pick-model"
                value={model}
                disabled={!live || picking.model !== undefined}
                data-tip="Model"
                data-tip-key="model"
                onChange={(e) => change('model', e.currentTarget.value)}
              >
                {modelOptions(thread?.model, caps?.models ?? []).map(([v, label]) => (
                  <option key={v} value={v}>
                    {label}
                  </option>
                ))}
              </select>
              {thread?.effort ? <span class="chat-meta">· {label(thread.effort)}</span> : null}
            </label>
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
            <VoiceButton
              threadId={threadId}
              disabled={closed !== null}
              keepFocus={keepFocus}
              onTranscript={onVoiceTranscript}
              onError={setError}
              onNotice={(msg) => announce(msg, 'voice')}
            />
            <span class="chat-composer-actions">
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
              {!active || text.trim() ? (
                <button
                  type="submit"
                  class={answerable ? 'chat-btn chat-btn-primary' : 'chat-btn chat-btn-primary chat-send-circle'}
                  disabled={!text.trim() || closed !== null}
                  data-tip={answerable ? `${primary}, with what you typed` : active ? 'Queue: sent when the agent finishes' : 'Send'}
                  data-tip-key="send"
                  onPointerDown={keepFocus}
                >
                  {answerable ? (
                    primary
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
    </div>
  )
}
