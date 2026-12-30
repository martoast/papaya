// One view per item type (docs/chat/04-chat-ui.md 4.2). Each takes the
// entry (an item, or a streaming overlay shaped like one) and renders text
// nodes only. Approval, question and plan cards show their state here; their
// buttons and keys come in U5.

import { useCallback, useContext, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { useGallery } from './Gallery.jsx'
import { Markdown } from '../markdown/Markdown.jsx'
import { formatElapsed } from '../helpers/tick.js'
import { Elapsed, Spinner, Toggle, WithBody } from './bits.jsx'
import { TimelineCtx } from './context.js'
import { errorWords } from './errorWords.js'
import { RequestCard } from '../requests/RequestCard.jsx'
import { interruptText, senderName } from '../rowText.js'
import { useThreadValue } from './Timeline.jsx'
import { agentName, agentWord } from './agentWords.js'
import { bindImageZoom } from './imageZoom.js'
import { VideoClip } from './VideoClip.jsx'
import { ReplyQuote } from '../reply/ReplyQuote.jsx'

const str = (v) => (typeof v === 'string' ? v : '')
const num = (v) => (Number.isFinite(v) ? v : 0)
const firstLine = (text) => str(text).split('\n').find((l) => l.trim()) ?? ''
const words = (text, n = 12) => {
  const w = str(text).trim().split(/\s+/)
  return w.length > n ? `${w.slice(0, n).join(' ')}…` : w.join(' ')
}
const size = (bytes) => {
  const b = num(bytes)
  if (b < 1024) return `${b} B`
  if (b < 1024 * 1024) return `${Math.round(b / 1024)} KB`
  return `${(b / 1024 / 1024).toFixed(1)} MB`
}
const duration = (e) => (e.startedAt && e.completedAt ? formatElapsed(e.completedAt - e.startedAt) : '')
// The ticker passes now - since; before `since` that is the time remaining.
const remaining = (ms) => formatElapsed(Math.max(0, -ms))
const clockTime = (ms) => new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })

// ---------------------------------------------------------------- messages

const FOLD_AT_REM = 22 // folds only when it at least doubles what is shown (14.3)

// A message's attachments (T3): images as thumbnails (tap: full screen),
// files as chips that open the file. The bytes come from the hub
// (GET /api/attachments/{id}), to whoever may see the chat.
// Media an agent produced (tool pictures, papaya-share) have "med" ids and
// their own route, served whether or not attachments are on.
// base: a shared chat's media path on the receiver's hub (shared/), under
// which every file of the owner's chat is fetched.
export const attachmentUrl = (a, base = '') =>
  base ? `${base}/${encodeURIComponent(str(a?.id))}` : str(a?.id).startsWith('med') ? `/api/media/${encodeURIComponent(str(a?.id))}` : `/api/attachments/${encodeURIComponent(str(a?.id))}`
const useMediaBase = () => str(useContext(TimelineCtx)?.mediaBase)

// The hub answers no-store, so each image is fetched once and kept as an
// shared object URL while mounted. Release retired pictures so long phone
// sessions do not retain every full-size image ever opened. A
// refusal (404: gone, or no longer visible) is not kept: it is tried again
// next time the message is drawn.
const imageUrls = new Map() // id -> shared download, reference count and expiry
function imageUrl(a, base = '') {
  const id = base + '|' + str(a?.id)
  if (!imageUrls.has(id)) {
    const p = fetch(attachmentUrl(a, base), { credentials: 'same-origin' })
      .then((r) => (r.ok ? r.blob() : Promise.reject(new Error(String(r.status)))))
      .then((b) => URL.createObjectURL(b))
    p.catch(() => imageUrls.delete(id))
    imageUrls.set(id, { promise: p, users: 0, timer: null })
  }
  const entry = imageUrls.get(id)
  clearTimeout(entry.timer)
  entry.users++
  return {
    promise: entry.promise,
    release() {
      if (--entry.users) return
      entry.timer = setTimeout(() => {
        if (imageUrls.get(id) !== entry || entry.users) return
        imageUrls.delete(id)
        entry.promise.then((url) => URL.revokeObjectURL(url), () => {})
      }, 15000)
    },
  }
}
function useImageUrl(a) {
  const base = useMediaBase()
  const [url, setUrl] = useState('')
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    let live = true
    const image = imageUrl(a, base)
    image.promise.then(
      (u) => live && setUrl(u),
      () => live && setFailed(true),
    )
    return () => {
      live = false
      image.release()
    }
  }, [a?.id, base])
  return { url, failed }
}

function Thumb({ image }) {
  const [trigger, viewer] = useGallery(image, ImageSlide)
  const { url, failed } = useImageUrl(image)
  if (failed)
    return (
      <span class="chat-attach-image" data-missing="true" title={str(image.name)}>
        Image unavailable
      </span>
    )
  return (
    <>
    <button type="button" class="chat-attach-image" aria-label={`Open ${str(image.name) || 'image'}`} {...trigger} disabled={!url}>
      {url ? <img src={url} alt={str(image.name)} decoding="async" /> : <span class="chat-attach-image-wait" />}
    </button>
    {viewer}
    </>
  )
}

function ImageSlide({ image }) {
  const { url, failed } = useImageUrl(image)
  const stage = useRef(null)
  const picture = useRef(null)
  useLayoutEffect(() => {
    if (url) return bindImageZoom(stage.current, picture.current)
  }, [url])
  return (
    <div class="chat-viewer-stage" ref={stage}>
      {url ? <img ref={picture} class="chat-viewer-img" draggable={false} src={url} alt={str(image.name)} /> : failed ? 'Image unavailable' : 'Loading…'}
    </div>
  )
}

function GalleryVideo({ file, src, label }) {
  const [trigger, viewer] = useGallery(file, ImageSlide)
  return (
    <div class="chat-gallery-clip">
      <VideoClip src={src} size={num(file.size)} label={label} />
      <button type="button" class="chat-gallery-open" aria-label="Open video in gallery" {...trigger}>
        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
          <path d="M3 9V3h6m6 0h6v6m0 6v6h-6m-6 0H3v-6" />
        </svg>
      </button>
      {viewer}
    </div>
  )
}

function Attachments({ list }) {
  const filesOn = useContext(TimelineCtx)?.filesOn === true
  const base = useMediaBase()
  if (!Array.isArray(list) || !list.length) return null
  const images = list.filter((a) => a?.kind === 'image' && a?.id)
  const files = list.filter((a) => !(a?.kind === 'image' && a?.id))
  return (
    <>
      {images.length ? (
        <ul class="chat-attach-images">
          {images.map((a) => (
            <li key={a.id}>
              <Thumb image={a} />
            </li>
          ))}
        </ul>
      ) : null}
      {files.length ? (
        <ul class="chat-attachments">
          {files.map((a, i) => (
            <li key={a?.id ?? i} class="chat-chip" title={str(a?.name)}>
              {a?.id && filesOn ? (
                <a class="chat-chip-name" href={attachmentUrl(a, base)} target="_blank" rel="noopener noreferrer">
                  {str(a?.name) || 'file'}
                </a>
              ) : (
                <span class="chat-chip-name">{str(a?.name) || 'file'}</span>
              )}
              {a?.size ? <span class="chat-chip-size">{size(a.size)}</span> : null}
            </li>
          ))}
        </ul>
      ) : null}
    </>
  )
}

// A queued message whose run was cancelled before it started (its sender's
// session ended, its device was removed, its rights changed, or it was taken
// off the queue): never sent. It says so, and its words go back into the
// composer on request, so it can be sent again.
const NOT_SENT = new Set(['cancelled'])

function useRun(runId) {
  const ctx = useContext(TimelineCtx)
  const select = useCallback((s, t) => (runId ? (s.selectThreadState(t)?.runs ?? []).find((r) => r.id === runId) ?? null : null), [runId])
  return useThreadValue(ctx?.store, ctx?.threadId, select)
}

function VoiceMicIcon() {
  return (
    <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <rect x="9" y="2" width="6" height="11" rx="3" />
      <path d="M5 10v2a7 7 0 0 0 14 0v-2" />
      <line x1="12" y1="19" x2="12" y2="22" />
    </svg>
  )
}

function UserBubble({ entry }) {
  const p = entry.payload ?? {}
  const ctx = useContext(TimelineCtx)
  const run = useRun(entry.runId)
  const notSent = NOT_SENT.has(run?.status ?? null)
  const delivery = p.steer === 'delivered' ? 'Delivered' : p.steer === 'requeued' ? 'Moved to queue' :
    run?.status === 'running' || run?.status === 'starting' ? 'Sending…' : 'Delivery unconfirmed'
  const isVoice = p.sender?.via === 'voice' || run?.origin === 'voice'
  const isImported = p.sender?.via === 'import' || p.imported === true
  const body = useRef(null)
  const [long, setLong] = useState(false)
  const [open, setOpen] = useState(false)
  useLayoutEffect(() => {
    const el = body.current
    if (!el) return
    const rem = parseFloat(getComputedStyle(document.documentElement).fontSize) || 16
    setLong(el.scrollHeight >= FOLD_AT_REM * rem)
  }, [p.text])
  return (
    <div class="chat-user">
      <div class="chat-bubble" data-folded={long && !open ? 'true' : undefined}>
        <SentReply quote={p.replyTo} />
        <div class="chat-bubble-body" ref={body}>
          <Markdown text={str(p.text)} breaks />
        </div>
        {long ? (
          <button type="button" class="chat-link chat-fold-more" aria-expanded={open ? 'true' : 'false'} onClick={() => setOpen(!open)}>
            {open ? 'Show less' : 'Show full message'}
          </button>
        ) : null}
      </div>
      <Attachments list={p.attachments} />
      {notSent ? (
        <p class="chat-meta chat-not-sent" role="status">
          Not sent.{' '}
          {ctx?.putBack && str(p.text) ? (
            <button type="button" class="chat-link" onClick={(e) => ctx.putBack(str(p.text), e.currentTarget)}>
              Edit and send again
            </button>
          ) : null}
        </p>
      ) : isVoice || isImported || p.intent === 'steer' || p.intent === 'queued' ? (
        <span class="chat-meta">
          {isVoice ? (
            <span class="chat-voice-pill" data-origin="voice">
              <VoiceMicIcon />
              Voice
            </span>
          ) : isImported ? (
            <span class="chat-import-pill" data-origin="import">
              Imported
            </span>
          ) : null}
          {(isVoice || isImported) && (p.intent === 'steer' || p.intent === 'queued') ? ' · ' : null}
          {p.intent === 'steer' ? delivery : p.intent === 'queued' ? 'Sent from queue' : null}
        </span>
      ) : null}
    </div>
  )
}

/** The picture (or a video's first one) beside a quoted message. */
export function ReplyThumb({ file }) {
  const base = useMediaBase()
  const kind = /^(image|video)\//.exec(str(file?.mime))?.[1]
  if (!kind || !str(file?.id)) return null
  if (kind === 'video') return <video class="chat-reply-thumb" src={`${attachmentUrl(file, base)}#t=0.1`} muted playsinline preload="metadata" aria-hidden="true" tabIndex={-1} />
  return <ReplyImage file={file} />
}

function ReplyImage({ file }) {
  const { url } = useImageUrl(file)
  return url ? <img class="chat-reply-thumb" src={url} alt="" /> : null
}

/** The message a sent one replies to: a tap goes to it when it is shown. */
export function SentReply({ quote }) {
  const ctx = useContext(TimelineCtx)
  if (!quote?.itemId) return null
  return <ReplyQuote quote={quote} agent={agentWord(ctx?.store?.selectThread?.(ctx.threadId)?.agent)} thumb={<ReplyThumb file={quote.file} />} onOpen={ctx?.goTo ? () => ctx.goTo(quote.itemId) : null} />
}

/** A message from another agent: one folded line that opens. */
function AgentMail({ entry, sender }) {
  const ctx = useContext(TimelineCtx)
  const [open, setOpen] = useState(false)
  const p = entry.payload ?? {}
  const to = ctx.store.selectThread(ctx.threadId)?.name || 'this thread'
  // An agent on a linked Papaya has no thread here to open.
  const remote = !!str(sender.hub)
  const who = senderName(sender)
  const openSender = () => {
    if (sender.threadId && !remote) document.dispatchEvent(new CustomEvent('papaya:open-thread', { detail: { threadId: sender.threadId } }))
  }
  return (
    <div class="chat-mail">
      <Toggle open={open} onToggle={() => setOpen(!open)}>
        <span class="chat-mail-who">
          {who || 'An agent'} → {to}
        </span>
        {open ? null : <span class="chat-mail-first">: {words(p.text)}</span>}
      </Toggle>
      {open ? (
        <div class="chat-mail-body">
          <Markdown text={str(p.text)} breaks />
          {sender.threadId && !remote ? (
            <button type="button" class="chat-link" onClick={openSender}>
              Open {str(sender.name) || 'the sender'}'s thread
            </button>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}

function UserMessage({ entry }) {
  const sender = entry.payload?.sender
  if (sender?.kind === 'agent') return <AgentMail entry={entry} sender={sender} />
  return <UserBubble entry={entry} />
}

function AssistantText({ entry }) {
  return <Markdown text={str(entry.payload?.text)} id={entry.id} streaming={entry.overlay === true || entry.streaming === true} />
}

function Thinking({ entry }) {
  const [open, setOpen] = useState(false)
  const text = str(entry.payload?.text)
  const live = entry.overlay === true || entry.status === 'running'
  // Nothing disclosed and nothing to load: a quiet status, nothing to open.
  if (!text && !entry.bodyOmitted) {
    return live ? (
      <div class="chat-thinking">
        <span class="chat-muted">Thinking…</span>
      </div>
    ) : null
  }
  return (
    <div class="chat-thinking">
      <Toggle open={open} onToggle={() => setOpen(!open)}>
        <span class="chat-muted">{text ? words(firstLine(text)) : live ? 'Thinking…' : 'Thought'}</span>
      </Toggle>
      {open ? <WithBody entry={entry}>{(item) => <div class="chat-thinking-body">{str(item.payload?.text)}</div>}</WithBody> : null}
    </div>
  )
}

// ---------------------------------------------------------------- work

const WORK = {
  command: { icon: '$', verb: (e, live) => (live ? 'Running' : 'Ran'), target: (p) => firstLine(p.description) || firstLine(p.input), code: true },
  file_change: {
    icon: '±',
    // Waiting for approval, nothing is written yet: "Wants to create …".
    verb: (e) =>
      e.status === 'waiting'
        ? ({ create: 'Wants to create', delete: 'Wants to delete' })[e.payload?.kind] ?? 'Wants to edit'
        : ({ create: 'Created', delete: 'Deleted' })[e.payload?.kind] ?? 'Edited',
    target: (p) => str(p.path),
    extra: (p, e) => (e?.status === 'waiting' ? '' : `+${num(p.additions)} −${num(p.deletions)}`),
  },
  file_read: { icon: '▤', verb: (e, live) => (live ? 'Reading' : 'Read'), target: (p) => (p.range ? `${str(p.path)} ${str(p.range)}` : str(p.path)) },
  search: {
    icon: '⌕',
    verb: (e, live) => (live ? 'Searching' : 'Searched'),
    target: (p) => str(p.pattern),
    extra: (p) => (Number.isFinite(p.resultCount) ? `${p.resultCount} found` : ''),
  },
  web: {
    icon: '◍',
    verb: (e, live) => (e.payload?.url ? (live ? 'Fetching' : 'Fetched') : live ? 'Searching the web' : 'Searched the web'),
    target: (p) => str(p.url) || str(p.query),
  },
  tool: { icon: '⚙', verb: (e, live) => (live ? 'Using' : 'Used'), target: (p) => (p.server ? `${str(p.server)}: ${str(p.name)}` : str(p.name)) },
}

function pretty(raw) {
  if (raw === undefined || raw === null) return ''
  if (typeof raw === 'string') return raw
  try {
    return JSON.stringify(raw, null, 2)
  } catch {
    return String(raw)
  }
}

function DiffText({ text }) {
  return (
    <pre class="chat-pre chat-diff">
      {str(text)
        .split('\n')
        .map((line, i) => (
          <span key={i} class={line.startsWith('+') ? 'chat-diff-add' : line.startsWith('-') ? 'chat-diff-del' : line.startsWith('@@') ? 'chat-diff-hunk' : undefined}>
            {line}
            {'\n'}
          </span>
        ))}
    </pre>
  )
}

function WorkDetail({ item }) {
  const p = item.payload ?? {}
  switch (item.type) {
    case 'command':
      return (
        <div class="chat-detail">
          <pre class="chat-pre chat-code">{str(p.input)}</pre>
          {p.output ? <pre class="chat-pre">{p.truncated ? `…\n${str(p.output)}` : str(p.output)}</pre> : <p class="chat-muted">{item.status === 'running' ? 'Output appears when it finishes.' : 'No output.'}</p>}
          {Number.isInteger(p.exitCode) ? <p class="chat-meta">exit {p.exitCode}</p> : null}
        </div>
      )
    case 'file_change':
      return <div class="chat-detail">{p.diff ? <DiffText text={p.diff} /> : <p class="chat-muted">{str(p.path)}</p>}</div>
    case 'tool':
      return (
        <div class="chat-detail">
          {p.input !== undefined ? <pre class="chat-pre chat-code">{pretty(p.input)}</pre> : null}
          {p.output ? <pre class="chat-pre">{str(p.output)}</pre> : null}
          {p.error && p.error !== p.output ? <pre class="chat-pre">{pretty(p.error)}</pre> : null}
        </div>
      )
    default:
      return (
        <div class="chat-detail">
          <p class="chat-muted">{[str(p.path) || str(p.url) || str(p.query), str(p.range), str(p.pattern)].filter(Boolean).join(' · ')}</p>
        </div>
      )
  }
}

function WorkRow({ entry }) {
  const [open, setOpen] = useState(false)
  const kind = WORK[entry.type]
  const p = entry.payload ?? {}
  const live = entry.status === 'running' || entry.status === 'pending'
  const failed = entry.status === 'failed' || p.failed === true || (Number.isInteger(p.exitCode) && p.exitCode !== 0)
  const extra = kind.extra?.(p, entry) ?? ''
  // A failure reads as one line (T3): what was tried, "failed", the reason in
  // words; the raw output stays folded under it.
  const reason = failed ? (entry.type === 'command' ? (Number.isInteger(p.exitCode) && p.exitCode !== 0 ? `exit ${p.exitCode}` : errorWords(p.error)) : errorWords(p.error ?? p.output ?? p.message)) : ''
  return (
    <div class="chat-work" data-live={live ? 'true' : undefined}>
      <Toggle open={open} onToggle={() => setOpen(!open)} class="chat-work-line">
        <span class="chat-work-icon" aria-hidden="true">
          {kind.icon}
        </span>
        <span class="chat-work-verb">{kind.verb(entry, live)}</span>
        <span class={kind.code ? 'chat-work-target chat-inline-code' : 'chat-work-target'}>{kind.target(p)}</span>
        {extra ? <span class="chat-meta">{extra}</span> : null}
        {failed ? (
          <span class="chat-work-failed" title={reason || undefined}>
            failed{reason ? `: ${reason}` : ''}
          </span>
        ) : null}
        <span class="chat-work-end">
          {live && entry.startedAt ? (
            <span class="chat-meta">
              <Spinner /> <Elapsed since={entry.startedAt} />
            </span>
          ) : (
            <span class="chat-meta">{duration(entry)}</span>
          )}
          {failed ? (
            <span class="chat-mark chat-mark-failed" aria-hidden="true">
              ✕
            </span>
          ) : entry.status === 'waiting' ? (
            <span class="chat-mark chat-mark-waiting">needs approval</span>
          ) : null}
        </span>
      </Toggle>
      {entry.type === 'tool' ? <ToolImages payload={p} /> : null}
      {open ? <WithBody entry={entry}>{(item) => <WorkDetail item={item} />}</WithBody> : null}
    </div>
  )
}

// The pictures a tool returned (a screenshot, a recording's frame): the
// proof, in view without opening the row; tap one for full screen.
function ToolImages({ payload }) {
  const images = Array.isArray(payload?.images) ? payload.images.filter((a) => a?.id) : []
  const omitted = num(payload?.imagesOmitted)
  if (!images.length && !omitted) return null
  return (
    <div class="chat-work-images">
      <Attachments list={images.map((a) => ({ ...a, kind: 'image' }))} />
      {omitted ? <p class="chat-meta">{omitted === 1 ? '1 picture was not kept (too large or not an image).' : `${omitted} pictures were not kept (too large or not images).`}</p> : null}
    </div>
  )
}

// ---------------------------------------------------------------- cards

const TODO_MARK = { completed: '✓', in_progress: '▸', pending: '○' }

function TodoList({ entry }) {
  const steps = Array.isArray(entry.payload?.steps) ? entry.payload.steps : []
  return (
    <div class="chat-card chat-todo">
      <p class="chat-card-title">
        Todo · {steps.filter((s) => s?.status === 'completed').length} of {steps.length} done
      </p>
      <ul>
        {steps.map((s, i) => (
          <li key={i} data-status={str(s?.status)}>
            <span class="chat-todo-mark" aria-hidden="true">
              {TODO_MARK[s?.status] ?? '○'}
            </span>
            <span class="chat-sr">{str(s?.status).replace('_', ' ')}: </span>
            {str(s?.text)}
          </li>
        ))}
      </ul>
    </div>
  )
}

function Subagent({ entry, row }) {
  const ctx = useContext(TimelineCtx)
  const p = entry.payload ?? {}
  const open = row?.open === true
  const live = entry.status === 'running'
  return (
    <div class="chat-subagent">
      <Toggle open={open} onToggle={() => ctx.toggle(`s:${entry.id}`)}>
        <span class="chat-work-verb">{str(p.name) || 'Subagent'}</span>
        <span class="chat-work-target">{words(firstLine(p.prompt), 10)}</span>
        {live && entry.startedAt ? (
          <span class="chat-meta">
            <Spinner /> <Elapsed since={entry.startedAt} />
          </span>
        ) : (
          <span class="chat-meta">{duration(entry)}</span>
        )}
      </Toggle>
      {live && p.progress ? <p class="chat-meta">{str(p.progress)}</p> : null}
      {open && p.result ? <div class="chat-subagent-result">{str(p.result)}</div> : null}
    </div>
  )
}

function Notice({ entry }) {
  const p = entry.payload ?? {}
  if (p.cause === 'voice_call') {
    return (
      <div class="chat-divider chat-voice-call" data-cause="voice_call" role="separator">
        <span>{str(p.text) || 'Voice call'}</span>
      </div>
    )
  }
  if (p.cause === 'session_import') {
    return (
      <div class="chat-divider chat-import-divider" data-cause="session_import" role="separator">
        <span>{str(p.text) || 'Imported session history'}</span>
      </div>
    )
  }
  return <p class={`chat-notice chat-notice-${p.level === 'warn' ? 'warn' : 'info'}`}>{str(p.text)}</p>
}

function ErrorRow({ entry }) {
  const p = entry.payload ?? {}
  const r = p.retry
  const retryAt = r && Number.isFinite(r.delayMs) && entry.updatedAt ? entry.updatedAt + r.delayMs : null
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!retryAt || retryAt <= Date.now()) return
    const t = setTimeout(() => setNow(Date.now()), retryAt - Date.now() + 50)
    return () => clearTimeout(t)
  }, [retryAt])
  const counter = r && Number.isFinite(r.attempt) ? ` (${r.attempt}${r.max ? ` of ${r.max}` : ''})` : ''
  // The reason in words; the raw message (a JSON body, a stack) folded under it.
  const raw = str(p.message)
  const words = errorWords(raw)
  const [open, setOpen] = useState(false)
  return (
    <div class="chat-error" role="alert">
      <p>{words || 'Something failed'}</p>
      {raw && raw.trim() !== words ? (
        <>
          <button type="button" class="chat-error-more" aria-expanded={open ? 'true' : 'false'} onClick={() => setOpen(!open)}>
            {open ? 'Hide details' : 'Details'}
          </button>
          {open ? <pre class="chat-pre">{raw}</pre> : null}
        </>
      ) : null}
      {retryAt && retryAt > now ? (
        <p class="chat-meta">
          retrying in <Elapsed since={retryAt} format={remaining} />
          {counter}
        </p>
      ) : r ? (
        <p class="chat-meta">retried{counter}</p>
      ) : null}
      {p.resetAt ? <p class="chat-meta">Limit resets at {clockTime(p.resetAt)}</p> : null}
    </div>
  )
}

function Compaction({ entry }) {
  const p = entry.payload ?? {}
  const k = (n) => `${Math.round(num(n) / 1000)}k`
  return (
    <div class="chat-divider" role="separator">
      <span>{p.beforeTokens ? `Context compacted ${k(p.beforeTokens)} → ${k(p.afterTokens)} tokens` : 'Context compacted'}</span>
    </div>
  )
}

// Where the conversation went from one agent to another (19.8): a divider
// that opens on what was handed over. Pending until the new agent's run
// starts with it; failed when it never reached the agent.
function Handoff({ entry }) {
  const [open, setOpen] = useState(false)
  const p = entry.payload ?? {}
  const from = Array.isArray(p.from) ? p.from : []
  const fromWords = [...new Set(from.map((f) => agentWord(f?.agent)))].join(', ') || 'the conversation'
  const to = agentWord(p.to?.agent)
  const rotation = p.rotation === true
  const failed = entry.status === 'failed'
  const pending = entry.status === 'pending' || entry.status === 'running'
  const omitted = (Array.isArray(p.omitted) ? p.omitted.length : 0) + num(p.omittedMore)
  const included = num(p.included)
  const runs = p.fromRun && p.toRun ? (p.fromRun === p.toRun ? `turn ${p.fromRun}` : `turns ${p.fromRun}–${p.toRun}`) : ''
  const title = rotation
    ? failed
      ? 'Fresh context failed'
      : pending
        ? 'Starting fresh context'
        : 'Fresh context'
    : `${failed ? 'Handoff failed' : pending ? 'Handing over' : 'Context handoff'} · ${fromWords} → ${to}`
  return (
    <div class="chat-handoff" data-status={entry.status} data-rotation={rotation ? 'true' : undefined}>
      {/* Not role=separator: a separator's content is presentational, so the toggle would be lost to assistive tech. */}
      <div class="chat-divider">
        <Toggle open={open} onToggle={() => setOpen(!open)} class="chat-handoff-line">
          <span>{title}</span>
        </Toggle>
      </div>
      {open ? (
        <div class="chat-handoff-body">
          <p>
            {rotation ? 'Started a fresh context window with the ledger and overview' : p.strategy === 'delta' ? `Only what ${to} missed` : 'The conversation so far'}
            {runs ? ` (${runs})` : ''}
            {included || omitted || p.bytes
              ? `: ${included} item${included === 1 ? '' : 's'} carried over${omitted ? `, ${omitted} left out to fit` : ''}${p.bytes ? `, ${size(p.bytes)}` : ''}`
              : ''}
            .
          </p>
          {p.to?.model ? <p class="chat-meta">Now answering: {agentName(p.to)}</p> : null}
          {failed && p.error ? <p class="chat-meta chat-handoff-error">{str(p.error)}</p> : null}
          {pending ? <p class="chat-meta">Goes to {to} with your message.</p> : null}
        </div>
      ) : null}
    </div>
  )
}

function Checkpoint({ entry }) {
  const [open, setOpen] = useState(false)
  const files = Array.isArray(entry.payload?.files) ? entry.payload.files : []
  const add = files.reduce((n, f) => n + num(f?.additions), 0)
  const del = files.reduce((n, f) => n + num(f?.deletions), 0)
  return (
    <div class="chat-checkpoint">
      <Toggle open={open} onToggle={() => setOpen(!open)}>
        <span>
          {files.length} file{files.length === 1 ? '' : 's'} changed
        </span>
        <span class="chat-diff-add">+{add}</span>
        <span class="chat-diff-del">−{del}</span>
      </Toggle>
      {open ? (
        <ul class="chat-files">
          {files.map((f, i) => (
            <li key={i}>
              <span class="chat-inline-code">{str(f?.path)}</span> <span class="chat-diff-add">+{num(f?.additions)}</span> <span class="chat-diff-del">−{num(f?.deletions)}</span>
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  )
}

function Interrupt({ entry }) {
  const ctx = useContext(TimelineCtx)
  const owner = ctx?.store?.selectThread?.(ctx.threadId)?.owner ?? ''
  return <p class="chat-notice">{interruptText(entry, { who: true, owner })}</p>
}

function AgentMessageItem({ entry }) {
  // Not an item type the hub sends (a message from an agent is a user_message
  // with an agent sender); kept so an older log still shows something.
  const p = entry.payload ?? {}
  return <p class="chat-notice">Message from {str(p.from) || 'an agent'}</p>
}

// Approval, plan and question cards answer through requests/ (U5).
function RequestItem({ entry }) {
  return <RequestCard entry={entry} ctx={useContext(TimelineCtx)} />
}

function Unknown({ entry }) {
  return <p class="chat-notice chat-muted">{str(entry.type)}</p>
}

// fileBadge is a document's short type label (PDF, XLSX…), fileMeta its
// type and size, for the download card.
export function fileBadge(f) {
  const ext = (str(f?.name).match(/\.([a-z0-9]{1,5})$/i)?.[1] ?? '').toUpperCase()
  if (ext) return ext
  return str(f?.mime) === 'application/pdf' ? 'PDF' : 'FILE'
}
export function fileMeta(f) {
  const n = Number(f?.size) || 0
  const size = n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : n >= 1024 ? `${Math.round(n / 1024)} KB` : `${n} B`
  return `${fileBadge(f)} · ${size} · tap to download`
}

// A picture, video or audio file the agent shared with papaya-share (proof
// of its work, a voice note): the picture as a thumbnail (tap: full screen),
// the video and the audio playable in place, streamed from the hub (it
// answers ranges, so seeking works), with the agent's caption under it.
function MediaItem({ entry }) {
  const base = useMediaBase()
  const f = entry.payload?.file ?? {}
  const caption = str(entry.payload?.caption)
  if (!str(f.id).startsWith('med')) return null
  return (
    <figure class="chat-media">
      {f.kind === 'video' ? (
        <GalleryVideo file={f} src={attachmentUrl(f, base)} label={caption || str(f.name) || 'Video'} />
      ) : f.kind === 'file' ? (
        // A document the agent fetched for the person (Alex, 2026-12-19: "get
        // me that PDF"): a card to open or save it; the hub serves it only as
        // a download.
        <a class="chat-media-file" href={attachmentUrl(f, base)} download={str(f.name) || true} aria-label={`Download ${str(f.name) || 'file'}`}>
          <span class="chat-media-file-icon" aria-hidden="true">{fileBadge(f)}</span>
          <span class="chat-media-file-text">
            <span class="chat-media-file-name">{str(f.name) || 'File'}</span>
            <span class="chat-media-file-meta chat-meta">{fileMeta(f)}</span>
          </span>
          <span class="chat-media-file-get" aria-hidden="true">↓</span>
        </a>
      ) : f.kind === 'audio' ? (
        // A voice note or a sample (Alex, 2026-12-13): the browser's own
        // player (play, pause, the time, seeking: the hub answers ranges).
        <div class="chat-media-audio">
          <span class="chat-media-audio-name chat-meta">{str(f.name) || 'Audio'}</span>
          <audio class="chat-media-audio-player" src={attachmentUrl(f, base)} controls preload="metadata" aria-label={caption || str(f.name) || 'Audio'} />
        </div>
      ) : (
        <Attachments list={[{ ...f, kind: 'image' }]} />
      )}
      {caption ? <figcaption class="chat-media-caption chat-meta">{caption}</figcaption> : null}
    </figure>
  )
}

// An away answer (P2): a person on a linked Papaya asked in this shared
// chat and their own model answered on their own Papaya, with no access to
// this machine. Text only; theirs, never this chat's agent's.
function AwayItem({ entry }) {
  const p = entry.payload ?? {}
  const who = str(p.from).split('@')[0] || 'Someone'
  return (
    <figure class="chat-away">
      <figcaption class="chat-away-head chat-meta">
        {who} answered with {str(p.model) || 'their own model'} on {str(p.hub) ? `their Papaya (${str(p.hub)})` : 'their Papaya'}
      </figcaption>
      <p class="chat-away-question">
        <span class="chat-meta">{who} asked: </span>
        {str(p.question)}
      </p>
      <div class="chat-away-answer">
        <Markdown text={str(p.answer)} />
      </div>
    </figure>
  )
}

export const VIEWS = {
  user_message: UserMessage,
  assistant_message: AssistantText,
  reasoning: Thinking,
  command: WorkRow,
  file_change: WorkRow,
  file_read: WorkRow,
  search: WorkRow,
  web: WorkRow,
  tool: WorkRow,
  todo_list: TodoList,
  plan: RequestItem,
  approval: RequestItem,
  question: RequestItem,
  subagent: Subagent,
  notice: Notice,
  error: ErrorRow,
  compaction: Compaction,
  handoff: Handoff,
  media: MediaItem,
  away: AwayItem,
  checkpoint: Checkpoint,
  interrupt: Interrupt,
  agent_message: AgentMessageItem,
}

/** The view for an item type; unknown types get a plain line. */
export const viewFor = (type) => VIEWS[type] ?? Unknown
