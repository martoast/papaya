// Home (Alex, 2026-12-10, after a friend's Glasshouse): the first page the
// person lands on. A greeting with one line of facts and the Conductor's
// latest brief (its words, with when it wrote them); then what needs them,
// answered right on the card (an approval or a question with the same card
// as in its chat; a decision with its options); then what is moving, what
// looks stuck and what the Conductor is doing about it, and what got done
// today; and a box to ask the Conductor. Facts: home.js (the hub's).
//
// An approval or question card here answers as it would in its chat: while
// Home is in front, the chats whose cards it shows count as in front
// (foreground.js setHomeFront), and their threads are kept loaded so the
// card is the live request (index.js homeKit).

import './home.css'
import { useEffect, useMemo, useRef, useState } from 'preact/hooks'
import { setHomeFront } from '../foreground.js'
import { ACTIVITY_EVENT } from '../conductor/activity.js'
import { WAITING_EVENT } from '../waiting/waiting.js'
import { WaitingItem } from '../waiting/WaitingView.jsx'
import { RequestBanner } from '../requests/RequestCard.jsx'
import { createHomeApi, factsLine, greeting, homeAge, movingWords, requestThreads } from './home.js'

const defaultApi = createHomeApi()

/** How often Home looks again on its own (events also reload it). */
export const HOME_REFRESH_MS = 20_000

/**
 * The page, kept fresh: loaded at start, on the waiting list's and the
 * Conductor's events, on coming back to the page, and every HOME_REFRESH_MS
 * while shown.
 */
function useHome(api, shown, win = globalThis) {
  const [home, setHome] = useState(null)
  const [error, setError] = useState('')
  const asked = useRef(0)
  const reload = useRef(null)
  reload.current = () => {
    const n = ++asked.current
    api.load().then(
      (h) => {
        if (n !== asked.current) return
        setHome(h)
        setError('')
      },
      (err) => {
        if (n !== asked.current) return
        setError(err?.message || 'Could not load Home.')
      },
    )
  }
  useEffect(() => {
    if (!shown) return undefined
    const load = () => reload.current()
    const onVisible = () => win.document?.visibilityState !== 'hidden' && load()
    load()
    const every = win.setInterval?.(load, HOME_REFRESH_MS)
    win.addEventListener?.(WAITING_EVENT, load)
    win.addEventListener?.(ACTIVITY_EVENT, load)
    win.document?.addEventListener?.('visibilitychange', onVisible)
    return () => {
      win.clearInterval?.(every)
      win.removeEventListener?.(WAITING_EVENT, load)
      win.removeEventListener?.(ACTIVITY_EVENT, load)
      win.document?.removeEventListener?.('visibilitychange', onVisible)
    }
  }, [api, shown])
  return { home, error, reload: () => reload.current() }
}

/** Keeps threads loaded while Home shows their cards, and Home in front for them. */
function useRequestFront(kit, ids, shown) {
  const key = ids.join(',')
  useEffect(() => {
    if (!shown || !kit) {
      setHomeFront(null)
      return undefined
    }
    for (const id of ids) kit.hold(id)
    setHomeFront(ids)
    return () => {
      setHomeFront(null)
      for (const id of ids) kit.release(id)
    }
  }, [key, shown, kit])
}

function ChatLink({ id, name, openThread }) {
  if (!id || !openThread) return <span class="home-chat">{name}</span>
  return (
    <button type="button" class="home-chat home-link" onClick={() => openThread(id)} title={`Open ${name}`}>
      {name}
    </button>
  )
}

/** An approval or question: the live card from its chat, or its words until it loads. */
function RequestNeed({ item, kit, now, openThread }) {
  const req = kit?.store.selectPendingRequest?.(item.chatId)
  return (
    <li class="home-card" data-kind={item.kind}>
      <div class="home-card-meta">
        <span class="home-kind">{item.kind === 'question' ? 'Question' : 'Approval'}</span>
        <ChatLink id={item.chatId} name={item.chatName} openThread={openThread} />
        <span class="home-age">{homeAge(item.at, now)}</span>
      </div>
      {kit && req ? (
        <RequestBanner store={kit.store} threadId={item.chatId} ui={kit.requestsUi} takeDraft={null} approval={kit.approval()} session={kit.session} />
      ) : (
        <>
          <p class="home-card-title">{item.title || 'An agent needs you'}</p>
          {item.context ? <p class="home-card-text">{item.context}</p> : null}
          <div class="home-card-actions">
            {openThread ? (
              <button type="button" class="lg-pill-btn" onClick={() => openThread(item.chatId)}>
                Open chat
              </button>
            ) : null}
          </div>
        </>
      )}
    </li>
  )
}

function AskedNeed({ item, now, openThread }) {
  return (
    <li class="home-card" data-kind="asked">
      <div class="home-card-meta">
        <span class="home-kind">Asked you</span>
        <ChatLink id={item.chatId} name={item.chatName} openThread={openThread} />
        <span class="home-age">{homeAge(item.at, now)}</span>
      </div>
      <p class="home-card-text">{item.context}</p>
      {openThread ? (
        <div class="home-card-actions">
          <button type="button" class="lg-pill-btn" onClick={() => openThread(item.chatId)}>
            Reply in the chat
          </button>
        </div>
      ) : null}
    </li>
  )
}

/** The box at the foot: a message to the Conductor, sent like one typed in its chat. */
function AskConductor({ kit, conductorId, openThread }) {
  const [text, setText] = useState('')
  const [sent, setSent] = useState(false)
  if (!kit || !conductorId) return null
  const send = (e) => {
    e.preventDefault()
    const t = text.trim()
    if (!t) return
    kit.outbox.send(conductorId, t)
    setText('')
    setSent(true)
  }
  return (
    <form class="home-ask" onSubmit={send}>
      <input
        type="text"
        class="home-ask-input"
        placeholder="Ask the Conductor anything…"
        aria-label="Ask the Conductor"
        value={text}
        onInput={(e) => (setText(e.currentTarget.value), setSent(false))}
      />
      <button type="submit" class="lg-pill-btn lg-pill-primary" disabled={!text.trim()}>
        Send
      </button>
      {sent ? (
        <button type="button" class="home-link home-ask-sent" onClick={() => openThread?.(conductorId)}>
          Sent. Open the Conductor
        </button>
      ) : null}
    </form>
  )
}

/**
 * @param {{kit?: object|null, openThread?: ((id: string) => void)|null, shown?: boolean, variant?: 'page'|'phone', api?: object, now?: number}} p
 */
export function HomeView({ kit = null, openThread = null, shown = true, variant = 'page', api = defaultApi, now = Date.now() }) {
  const { home, error, reload } = useHome(api, shown)
  const ids = useMemo(() => (home ? requestThreads(home) : []), [home])
  useRequestFront(kit, ids, shown)
  // Re-render when a held thread's request arrives or changes.
  const [, bump] = useState(0)
  useEffect(() => {
    if (!kit || !ids.length) return undefined
    const offs = ids.map((id) => kit.store.subscribe(id, () => bump((n) => n + 1)))
    return () => offs.forEach((off) => off())
  }, [kit, ids.join(',')])
  const [showAll, setShowAll] = useState(false)
  const [dropped, setDropped] = useState(() => new Set())

  if (!home) {
    return (
      <section class="home" data-variant={variant} aria-label="Home">
        <p class="home-quiet" role={error ? 'alert' : 'status'}>
          {error || 'Loading…'}
        </p>
      </section>
    )
  }
  const needs = home.needs.filter((it) => !dropped.has(it.id))
  const shownNeeds = showAll ? needs : needs.slice(0, 6)
  const done = (id) => {
    setDropped((s) => new Set(s).add(id))
    reload()
  }
  return (
    <section class="home" data-variant={variant} aria-label="Home">
      <header class="home-head">
        <h1 class="home-greeting">{greeting(new Date(now))}</h1>
        <p class="home-facts">{factsLine({ ...home, needs })}</p>
        {home.brief ? (
          <div class="home-brief">
            <p class="home-brief-text">{home.brief.text}</p>
            <p class="home-brief-by">The Conductor, {homeAge(home.brief.at, now) === 'just now' ? 'just now' : `${homeAge(home.brief.at, now)} ago`}</p>
          </div>
        ) : null}
        {error ? (
          <p class="home-error" role="alert">
            {error}
          </p>
        ) : null}
      </header>

      {needs.length ? (
        <section class="home-section" aria-labelledby="home-needs">
          <h2 class="home-h2" id="home-needs">
            Needs you <span class="home-count">{needs.length}</span>
          </h2>
          <ul class="home-cards">
            {shownNeeds.map((it) =>
              it.kind === 'approval' || it.kind === 'question' ? (
                <RequestNeed key={it.id} item={it} kit={kit} now={now} openThread={openThread} />
              ) : it.kind === 'decision' ? (
                <WaitingItem key={it.id} item={it} now={now} openThread={openThread} onDone={done} />
              ) : (
                <AskedNeed key={it.id} item={it} now={now} openThread={openThread} />
              ),
            )}
          </ul>
          {needs.length > shownNeeds.length ? (
            <button type="button" class="home-more" onClick={() => setShowAll(true)}>
              Show all {needs.length}
            </button>
          ) : null}
        </section>
      ) : null}

      {home.stuck.length ? (
        <section class="home-section" aria-labelledby="home-stuck">
          <h2 class="home-h2" id="home-stuck">
            Stuck
          </h2>
          <ul class="home-rows">
            {home.stuck.map((s) => (
              <li key={s.chatId} class="home-row" data-kind="stuck">
                <ChatLink id={s.chatId} name={s.name} openThread={openThread} />
                <span class="home-row-text">{s.what}</span>
                {s.doing ? <span class="home-row-doing">The Conductor: {s.doing}</span> : null}
                <span class="home-age">{homeAge(s.at, now)}</span>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      {home.moving.length ? (
        <section class="home-section" aria-labelledby="home-moving">
          <h2 class="home-h2" id="home-moving">
            Moving
          </h2>
          <ul class="home-rows">
            {home.moving.map((c) => (
              <li key={c.chatId} class="home-row" data-state={c.state}>
                <span class="home-dot" data-state={c.state} aria-hidden="true" />
                <ChatLink id={c.chatId} name={c.name} openThread={openThread} />
                <span class="home-row-text">{c.goal ? c.goal : movingWords(c)}</span>
                <span class="home-age" title={movingWords(c)}>
                  {homeAge(c.at, now)}
                </span>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      {home.done.length ? (
        <section class="home-section" aria-labelledby="home-done">
          <h2 class="home-h2" id="home-done">
            Done today
          </h2>
          <ul class="home-rows">
            {home.done.map((d, i) => (
              <li key={`${d.kind}:${d.chatId}:${d.at}:${i}`} class="home-row" data-kind="done">
                <span class="home-check" aria-hidden="true">
                  ✓
                </span>
                <span class="home-row-text home-done-text">{d.title}</span>
                {d.chatName ? <ChatLink id={d.chatId} name={d.chatName} openThread={openThread} /> : null}
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      <AskConductor kit={kit} conductorId={home.conductorId} openThread={openThread} />
    </section>
  )
}
