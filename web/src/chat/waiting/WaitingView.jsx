// "Waiting on you": every open decision across the person's chats, in one
// list (logic: waiting.js). The sidebar and the phone home show an entry with
// the count (WaitingShelf) only when something waits; it opens the list in a
// sheet. A decision the Conductor put is answered here (an option, a few
// words, or Dismiss); an approval, a question or a plain-text ask is answered
// on its card in its chat, which the item opens.

import './waiting.css'
import { useEffect, useRef, useState } from 'preact/hooks'
import { createPortal } from 'preact/compat'
import { Sheet } from '../sheet/Sheet.jsx'
import { ACTIVITY_EVENT } from '../conductor/activity.js'
import { MAX_ANSWER, WAITING_EVENT, answersHere, createWaitingApi, foldContext, isLong, waitingAge, waitingCount, waitingKind, withoutItem } from './waiting.js'

// One api for every shelf: a new one per render would restart the effect
// below on every render (as NotifyBanner's).
const defaultApi = createWaitingApi()

/**
 * The list, kept fresh: fetched at start, on WAITING_EVENT, on the
 * Conductor's activity and on coming back to the page. Only the newest answer
 * counts. A hub without the route (or offline) shows nothing.
 * @returns {{items: object[], state: 'loading'|'ready'|'error', error: string, reload: () => void, drop: (id: string) => void}}
 */
export function useWaiting(api = defaultApi, win = globalThis) {
  const [items, setItems] = useState([])
  const [state, setState] = useState('loading')
  const [error, setError] = useState('')
  const asked = useRef(0)
  const live = useRef(true)
  const reload = useRef(null)
  reload.current = () => {
    const n = ++asked.current
    return api.list().then(
      (list) => {
        if (!live.current || n !== asked.current) return
        setItems(list)
        setError('')
        setState('ready')
      },
      (err) => {
        if (!live.current || n !== asked.current) return
        setItems([])
        setError(err?.message || 'Could not load what is waiting.')
        setState('error')
      },
    )
  }
  useEffect(() => {
    live.current = true
    const load = () => reload.current()
    const onVisible = () => win.document?.visibilityState !== 'hidden' && load()
    load()
    win.addEventListener?.(WAITING_EVENT, load)
    win.addEventListener?.(ACTIVITY_EVENT, load)
    win.document?.addEventListener?.('visibilitychange', onVisible)
    return () => {
      live.current = false
      win.removeEventListener?.(WAITING_EVENT, load)
      win.removeEventListener?.(ACTIVITY_EVENT, load)
      win.document?.removeEventListener?.('visibilitychange', onVisible)
    }
  }, [api])
  return {
    items,
    state,
    error,
    reload: () => reload.current(),
    // Gone here at once; the next fetch says what the hub has.
    drop: (id) => {
      asked.current++
      setItems((cur) => withoutItem(cur, id))
    },
  }
}

export function WaitingItem({ item, now, api = defaultApi, openThread, onDone }) {
  const k = waitingKind(item.kind)
  const long = isLong(item.context)
  const [open, setOpen] = useState(false)
  const [text, setText] = useState('')
  const [busy, setBusy] = useState('') // '' | the label of what is being sent
  const [error, setError] = useState('')
  const here = answersHere(item)
  const send = (what, p) => {
    if (busy) return
    setBusy(what)
    setError('')
    Promise.resolve()
      .then(p)
      .then(
        () => onDone(item.id),
        (err) => {
          setError(err?.message || 'That did not work.')
          setBusy('')
        },
      )
  }
  const answer = (body, what) => send(what, () => api.answer(item.id, body))
  const titleId = `waiting-title-${item.id}`
  const at = new Date(item.at)
  return (
    <li class="waiting-item" data-kind={k.tone} aria-labelledby={titleId}>
      <div class="waiting-meta">
        <span class="waiting-kind">{k.word}</span>
        {item.chatName ? (
          item.chatId && openThread ? (
            <button type="button" class="waiting-chat" onClick={() => openThread(item.chatId)} title={`Open ${item.chatName}`}>
              {item.chatName}
            </button>
          ) : (
            <span class="waiting-chat" data-plain="true">
              {item.chatName}
            </span>
          )
        ) : null}
        <time class="waiting-age" dateTime={Number.isFinite(at.getTime()) ? at.toISOString() : undefined} title={at.toLocaleString()}>
          {waitingAge(item.at, now)}
        </time>
      </div>
      <p class="waiting-title" id={titleId}>
        {item.title || (here ? 'The Conductor asks you' : 'An agent needs you')}
      </p>
      {item.context ? (
        <div class="waiting-context">
          <p class="waiting-context-text">{long && !open ? foldContext(item.context) : item.context}</p>
          {long ? (
            <button type="button" class="waiting-more" aria-expanded={open ? 'true' : 'false'} onClick={() => setOpen((o) => !o)}>
              {open ? 'Show less' : 'Show more'}
            </button>
          ) : null}
        </div>
      ) : null}
      {here ? (
        <div class="waiting-answer">
          {item.options.length ? (
            <div class="waiting-options" role="group" aria-label="Options">
              {item.options.map((o) => (
                <button key={o.label} type="button" class="lg-pill-btn waiting-option" disabled={!!busy} aria-busy={busy === o.label ? 'true' : undefined} onClick={() => answer({ option: o.label }, o.label)}>
                  {busy === o.label ? 'Sending…' : o.label}
                </button>
              ))}
            </div>
          ) : null}
          <form
            class="waiting-reply"
            onSubmit={(e) => {
              e.preventDefault()
              if (text.trim()) answer({ text }, 'text')
            }}
          >
            <input
              type="text"
              class="waiting-input"
              placeholder={item.options.length ? 'Or answer in your words' : 'Your answer'}
              aria-label={`Answer: ${item.title || 'the Conductor'}`}
              maxLength={MAX_ANSWER}
              value={text}
              disabled={!!busy}
              onInput={(e) => setText(e.currentTarget.value)}
            />
            <button type="submit" class="lg-pill-btn lg-pill-primary waiting-send" disabled={!!busy || !text.trim()}>
              {busy === 'text' ? 'Sending…' : 'Send'}
            </button>
          </form>
          <div class="waiting-actions">
            <button type="button" class="waiting-dismiss" disabled={!!busy} onClick={() => send('dismiss', () => api.dismiss(item.id))}>
              {busy === 'dismiss' ? 'Dismissing…' : 'Dismiss'}
            </button>
          </div>
        </div>
      ) : item.chatId && openThread ? (
        <div class="waiting-actions">
          <button type="button" class="lg-pill-btn waiting-open" onClick={() => openThread(item.chatId)}>
            Open chat
          </button>
        </div>
      ) : null}
      {error ? (
        <p class="waiting-error" role="alert">
          {error}
        </p>
      ) : null}
    </li>
  )
}

/**
 * The list. items/state/error come from useWaiting; onDone(id) after an
 * answer or a dismissal.
 * @param {{items: object[], state?: string, error?: string, api?: object, openThread?: ((id: string) => void)|null, onDone?: (id: string) => void, now?: number}} p
 */
export function WaitingView({ items, state = 'ready', error = '', api = defaultApi, openThread = null, onDone = () => {}, now = Date.now() }) {
  return (
    <div class="waiting" role="region" aria-label="Waiting on you">
      {state === 'loading' && !items.length ? <p class="waiting-empty">Loading…</p> : null}
      {state === 'error' && !items.length ? (
        <p class="waiting-empty" role="alert">
          {error}
        </p>
      ) : null}
      {state === 'ready' && !items.length ? <p class="waiting-empty">Nothing is waiting on you.</p> : null}
      {items.length ? (
        <ul class="waiting-list">
          {items.map((it) => (
            <WaitingItem key={it.id} item={it} now={now} api={api} openThread={openThread} onDone={onDone} />
          ))}
        </ul>
      ) : null}
    </div>
  )
}

const ICON = (
  <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" aria-hidden="true">
    <circle cx="8" cy="8" r="6.25" />
    <path d="M8 4.75V8l2.25 1.5" />
  </svg>
)

/**
 * The entry ("Waiting on you" and the count), shown only when something
 * waits, and the sheet it opens. variant: 'nav' (desktop sidebar) or 'phone'.
 * @param {{onOpen: (threadId: string) => void, variant?: 'nav'|'phone', api?: object, win?: Window, startOpen?: boolean}} p
 */
export function WaitingShelf({ onOpen, variant = 'nav', api = defaultApi, win = globalThis, startOpen = false, onShowAll = null }) {
  const w = useWaiting(api, win)
  const [open, setOpen] = useState(startOpen)
  const opener = useRef(null)
  useTickWhile(open, 30000) // the ages
  const count = waitingCount(w.items)
  const close = () => setOpen(false)
  const openThread = (id) => {
    setOpen(false)
    onOpen?.(id)
  }
  const done = (id) => {
    w.drop(id)
    w.reload()
  }
  const label = `Waiting on you: ${count} ${count === 1 ? 'item' : 'items'}`
  return (
    <>
      {count > 0 ? (
        // Where Home is (it lists the same, as full cards), the entry opens
        // Home; otherwise the list in a sheet.
        <button type="button" ref={opener} class="waiting-entry" data-variant={variant} aria-label={label} aria-haspopup={onShowAll ? undefined : 'dialog'} onClick={() => (onShowAll ? onShowAll() : setOpen(true))}>
          {ICON}
          <span class="waiting-entry-label">Waiting on you</span>
          <span class="waiting-entry-count">{count}</span>
        </button>
      ) : null}
      {open
        ? createPortal(
            <Sheet open onClose={close} title="Waiting on you" detent={0.8} opener={opener} action={{ label: 'Done', onSelect: close }}>
              <WaitingView items={w.items} state={w.state} error={w.error} api={api} openThread={openThread} onDone={done} />
            </Sheet>,
            document.body,
          )
        : null}
    </>
  )
}

function useTickWhile(on, ms) {
  const [, setN] = useState(0)
  useEffect(() => {
    if (!on) return
    const t = setInterval(() => setN((n) => n + 1), ms)
    return () => clearInterval(t)
  }, [on, ms])
}
