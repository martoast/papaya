// Approval, plan and question cards (package U5, 04 4.7). The same request
// shows twice: as a card in the timeline where it was asked, and as a banner
// above the composer, so it can be answered without scrolling. Both read the
// request from the store and the answering state from requests/ui.js.
//
// - Approval: Allow (Enter), Always allow this session (when offered), Deny
//   (Esc). Typing a reply in the composer denies with that text as feedback.
// - Plan: Approve and build, Keep planning (with the composer's text as
//   feedback), Copy.
// - Question: one question at a time, keys 1 to 9 pick, a single choice moves
//   on after a short pause, multi-select has Next; the composer's text is the
//   "other" answer.
// - A withdrawn request closes its card as cancelled; an answer the agent never
//   received says so; a refused answer names why (a device that may not
//   approve, someone who already answered).

import './requests.css'
import { useCallback, useEffect, useReducer, useState } from 'preact/hooks'
import { useThreadValue } from '../timeline/Timeline.jsx'
import { useDelayed } from '../timeline/bits.jsx'
import { Markdown } from '../markdown/Markdown.jsx'
import { answerFor, isLast } from './question.js'

const str = (v) => (typeof v === 'string' ? v : '')
const DECIDED = { allow: 'Allowed', allow_session: 'Allowed for this session', deny: 'Denied', cancel: 'Denied and stopped' }

/** The request with this id, re-read when the thread changes. */
export function useRequest(store, threadId, requestId) {
  const select = useCallback((s, t) => (requestId ? s.selectRequest(t, requestId) : null), [requestId])
  return useThreadValue(store, threadId, select)
}

/** Re-renders when the answering state changes. */
export function useRequestsUi(ui) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => ui?.subscribe(bump), [ui])
  return ui
}

// Once a request is no longer pending its local answering state is dropped.
function useSettle(ui, request) {
  useEffect(() => {
    if (ui && request && request.status !== 'pending') ui.settle(request.id)
  }, [ui, request?.id, request?.status])
}

/** The answering line: sending, refused, or nothing. */
function AnswerState({ ui, request }) {
  const st = ui?.responder.state(request.id)
  const busy = useDelayed(st && (st.phase === 'sending' || st.phase === 'sent') ? 'Answering…' : null)
  if (st?.phase === 'error') {
    const earlier = st.unknown ? st.command : null
    const said = earlier ? (earlier.answers ? 'your answers' : `“${DECIDED[earlier.decision] ?? earlier.decision}”`) : ''
    return (
      <p class="chat-req-error" role="alert">
        {earlier ? `You answered ${said}. ` : ''}
        {st.error}
      </p>
    )
  }
  return busy ? <p class="chat-meta">{busy}</p> : null
}

/** How a request that is no longer pending ended, in words. */
export function endedText(request, item) {
  switch (request?.status) {
    case 'cancelled':
      return 'Cancelled: the agent withdrew it'
    case 'expired':
      return 'Expired before anyone answered'
    case 'undeliverable': {
      // Never sent: the agent did not get it (the session that gave it ended,
      // its device was removed, its rights changed, or the agent's process
      // ended first). What was answered stays on the card; the hub's notice
      // beside it says why.
      const a = request.answer ?? {}
      const said = a.decision ? `“${DECIDED[a.decision] ?? str(a.decision)}”` : a.answers ? 'Your answers' : 'Your answer'
      const feedback = typeof a.feedback === 'string' && a.feedback ? ` · “${a.feedback}”` : ''
      return `${a.decision ? `Your answer ${said}` : said}${feedback} was not sent. If the agent still needs it, it asks again.`
    }
    case 'resolved': {
      const a = request.answer ?? {}
      const decision = a.decision ?? item?.payload?.decision
      const feedback = a.feedback ?? item?.payload?.feedback
      const word = request.kind === 'plan' ? (decision === 'allow' ? 'Approved' : 'Kept planning') : (DECIDED[decision] ?? 'Answered')
      return feedback ? `${word} · “${feedback}”` : word
    }
    default:
      return ''
  }
}

const keepFocus = (e) => e.preventDefault()

import { ApprovalGate } from './ApprovalGate.jsx'

function ApprovalButtons({ ui, request, takeDraft, approval, session }) {
  const approveHere = approval === 'here'
  const options = Array.isArray(request.payload?.options) ? request.payload.options : []
  const has = (id) => options.length === 0 || options.some((o) => o.id === id)
  // An answer whose outcome is unknown: only that same answer may go again
  // (same id, applied at most once); a different decision could race it.
  const earlier = ui.responder.pendingAnswer(request.id)
  const blocked = (decision) => Boolean(earlier && earlier.decision !== decision)
  const busy = ui.responder.state(request.id)?.phase === 'sending' || !approveHere
  const label = (id, fallback) => options.find((o) => o.id === id)?.label || fallback
  if (request.kind === 'plan') {
    const copy = () => navigator.clipboard?.writeText(str(request.payload?.markdown)).catch(() => {})
    return (
      <div class="chat-req-actions">
        <button type="button" class="chat-btn chat-btn-primary" disabled={busy || blocked('allow')} data-tip="Approve and build" data-tip-key="allow" onPointerDown={keepFocus} onClick={() => ui.decide(request, 'allow')}>
          Approve and build
        </button>
        <button type="button" class="chat-btn" disabled={busy || blocked('deny')} data-tip="Keep planning, with what you typed as feedback" onPointerDown={keepFocus} onClick={() => ui.decide(request, 'deny', takeDraft?.() ?? '')}>
          Keep planning
        </button>
        <button type="button" class="chat-btn" onPointerDown={keepFocus} onClick={copy}>
          Copy
        </button>
        <ApprovalGate approval={approval} session={session} />
      </div>
    )
  }
  return (
    <div class="chat-req-actions">
      {has('allow') ? (
        <button type="button" class="chat-btn chat-btn-primary chat-btn-approve" disabled={busy || blocked('allow')} data-tip="Allow" data-tip-key="allow" onPointerDown={keepFocus} onClick={() => ui.decide(request, 'allow')}>
          {label('allow', 'Allow')}
        </button>
      ) : null}
      {options.some((o) => o.id === 'allow_session') ? (
        <button type="button" class="chat-btn" disabled={busy || blocked('allow_session')} onPointerDown={keepFocus} onClick={() => ui.decide(request, 'allow_session')}>
          {label('allow_session', 'Always allow this session')}
        </button>
      ) : null}
      {has('deny') ? (
        <button type="button" class="chat-btn chat-btn-decline" disabled={busy || blocked('deny')} data-tip="Deny" data-tip-key="deny" onPointerDown={keepFocus} onClick={() => ui.decide(request, 'deny', takeDraft?.() ?? '')}>
          {label('deny', 'Deny')}
        </button>
      ) : null}
      <ApprovalGate approval={approval} session={session} />
    </div>
  )
}

/** The current question of a request, with its options as numbered buttons. */
export function QuestionControls({ ui, request }) {
  const s = ui.question(request)
  const q = s.questions[s.step]
  if (!q) return null
  const picked = s.picks[q.question] ?? []
  const busy = ui.responder.state(request.id)?.phase === 'sending'
  // Answers whose outcome is unknown: the picks stay as sent, so only the same
  // answers can go again (same id, applied at most once).
  const locked = Boolean(ui.responder.pendingAnswer(request.id))
  const total = s.questions.length
  return (
    <div class="chat-question-live">
      <p class="chat-meta">
        {total > 1 ? `Question ${s.step + 1} of ${total}` : 'Question'}
        {q.header ? ` · ${q.header}` : ''}
        {q.multiSelect ? ' · choose any' : ''}
      </p>
      <p class="chat-question-text">{q.question}</p>
      <ol class="chat-options chat-options-live">
        {(q.options ?? []).map((o, i) => (
          <li key={i}>
            <button
              type="button"
              class="chat-option"
              aria-pressed={picked.includes(o.label) ? 'true' : 'false'}
              disabled={busy || locked}
              onPointerDown={keepFocus}
              onClick={() => ui.pick(request, i)}
            >
              {i < 9 ? <kbd class="chat-key">{i + 1}</kbd> : null}
              <span>{o.label}</span>
              {o.description ? <span class="chat-muted"> · {o.description}</span> : null}
            </button>
          </li>
        ))}
      </ol>
      {s.typed[q.question] ? <p class="chat-meta">Your answer: {s.typed[q.question]}</p> : null}
      <div class="chat-req-actions">
        {s.step > 0 ? (
          <button type="button" class="chat-btn" onPointerDown={keepFocus} onClick={() => ui.back(request)}>
            Back
          </button>
        ) : null}
        {q.multiSelect || answerFor(s) ? (
          <button type="button" class="chat-btn chat-btn-primary" disabled={busy || !answerFor(s)} onPointerDown={keepFocus} onClick={() => ui.confirm(request)}>
            {isLast(s) ? 'Send answers' : 'Next'}
          </button>
        ) : null}
      </div>
    </div>
  )
}

/** The answering controls of a pending request (no surrounding card). */
export function RequestControls({ ui, request, takeDraft, approval = null, session = null }) {
  if (request.kind === 'question') return <QuestionControls ui={ui} request={request} />
  return <ApprovalButtons ui={ui} request={request} takeDraft={takeDraft} approval={approval} session={session} />
}

/** The card in the timeline for an approval, plan or question item. */
const selectPinned = (s, t) => s.selectPendingRequest(t)

// On a phone the request waiting for an answer is answered in the card pinned
// above the composer (RequestBanner); in the timeline it is one line that
// brings that card into view, not a second full card.
const WAITING_WORDS = { approval: 'Waiting for approval', question: 'Waiting for your answer', plan: 'Plan waiting for review' }
function jumpToPinned(from) {
  const host = from.closest('.chat-host') ?? from.closest('.chat') ?? document
  const banner = host.querySelector('.chat-banner-request')
  if (!banner) return
  banner.scrollIntoView({ block: 'nearest' })
  const target = [...banner.querySelectorAll('button, [tabindex]')].find((b) => !b.disabled)
  if (target) target.focus({ preventScroll: true })
  else {
    banner.tabIndex = -1
    banner.focus({ preventScroll: true })
  }
}

export function RequestCard({ entry, ctx }) {
  const p = entry.payload ?? {}
  const request = useRequest(ctx.store, ctx.threadId, p.requestId)
  const pinnedRequest = useThreadValue(ctx.store, ctx.threadId, selectPinned)
  const ui = useRequestsUi(ctx.requestsUi)
  useSettle(ui, request)
  const pending = request ? request.status === 'pending' : entry.status === 'waiting' || entry.status === 'pending'
  const ended = request ? endedText(request, entry) : ''
  const kind = entry.type
  // This request is the one pinned above the composer (answered there on a phone).
  const pinned = pending && !!request && !!ui && request === pinnedRequest
  return (
    <>
      {pinned ? (
        <button type="button" class="chat-req-jump" onClick={(e) => jumpToPinned(e.currentTarget)}>
          <span class="chat-req-jump-dot" aria-hidden="true" />
          <span>{WAITING_WORDS[kind] ?? 'Waiting for you'}</span>
          {kind === 'approval' && p.title ? <span class="chat-req-jump-what">· {str(p.title)}</span> : null}
        </button>
      ) : null}
    <div class={`chat-card chat-${kind}`} data-pending={pending ? 'true' : undefined} data-pinned={pinned ? 'true' : undefined} data-request-status={request?.status}>
      {kind === 'plan' ? (
        <>
          <p class="chat-card-title">Plan</p>
          <Markdown text={str(p.markdown)} />
        </>
      ) : kind === 'question' ? (
        pending && request && ui ? null : (
          <QuestionSummary entry={entry} request={request} />
        )
      ) : (
        <>
          {pending ? <p class="chat-card-eyebrow">Approval needed</p> : null}
          <p class="chat-card-title">{str(p.title) || 'Approval'}</p>
          {p.detail ? <pre class="chat-pre chat-code">{str(p.detail)}</pre> : null}
          {p.reason ? <p class="chat-muted">{str(p.reason)}</p> : null}
        </>
      )}
      {pending && request && ui ? (
        <>
          <RequestControls ui={ui} request={request} takeDraft={ctx.takeDraft} approval={ctx.approval} session={ctx.session} />
          <AnswerState ui={ui} request={request} />
        </>
      ) : (
        <p class="chat-meta" data-ended={request?.status} role={request?.status === 'undeliverable' ? 'status' : undefined}>
          {ended || (pending ? 'Needs an answer' : '')}
          {request?.status === 'undeliverable' && typeof request.answer?.feedback === 'string' && request.answer.feedback && ctx?.putBack ? (
            <>
              {' '}
              <button type="button" class="chat-link" onClick={(e) => ctx.putBack(request.answer.feedback, e.currentTarget)}>
                Put the words back in the composer
              </button>
            </>
          ) : null}
        </p>
      )}
    </div>
    </>
  )
}

function QuestionSummary({ entry, request }) {
  const p = entry.payload ?? {}
  const qs = Array.isArray(p.questions) ? p.questions : []
  const answers = request?.answer?.answers ?? p.answers ?? {}
  return (
    <div class="chat-question-done">
      {qs.map((q, i) => (
        <p key={i} class="chat-muted">
          {str(q?.header) || str(q?.question)}: <span class="chat-answer">{str(answers[q?.question]) || '—'}</span>
        </p>
      ))}
    </div>
  )
}

/** The banner above the composer for the request that needs the person now. */
export function RequestBanner({ store, threadId, ui, takeDraft, approval = null, session = null }) {
  const select = useCallback((s, t) => s.selectPendingRequest(t), [])
  const request = useThreadValue(store, threadId, select)
  useRequestsUi(ui)
  if (!request || !ui) return null
  const p = request.payload ?? {}
  const title =
    request.kind === 'question' ? 'The agent asks' : request.kind === 'plan' ? 'The plan is ready' : str(p.title) || 'Needs approval'
  return (
    <div class="chat-banner chat-banner-request" role="alert" data-kind={request.kind}>
      <div class="chat-banner-request-body">
        <p class="chat-card-title">{title}</p>
        {request.kind !== 'question' && request.kind !== 'plan' && p.detail ? <p class="chat-banner-detail chat-inline-code">{str(p.detail).split('\n')[0]}</p> : null}
        <RequestControls ui={ui} request={request} takeDraft={takeDraft} approval={approval} session={session} />
        <AnswerState ui={ui} request={request} />
      </div>
    </div>
  )
}
