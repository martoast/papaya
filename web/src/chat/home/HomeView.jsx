// Home (Alex, 2026-12-10, after a friend's Glasshouse): the first page the
// person lands on. A greeting with one line of facts and the Conductor's
// latest brief (its words, with when it wrote them); then what needs them,
// answered right on the card (an approval or a question with the same card
// as in its chat; a decision with its options); then what is moving, what
// looks stuck and what the Conductor is doing about it, and what got done
// today. Talking to the Conductor is its own chat. Facts: home.js (the hub's).
//
// An approval or question card here answers as it would in its chat: while
// Home is in front, exactly the requests whose live cards it renders count
// as in front (foreground.js setHomeFront; never another request of the
// chat, nor a card below "Show all"), and their threads are kept loaded so
// the card is the live request (index.js homeKit).

import './home.css'
import { Markdown } from '../markdown/Markdown.jsx'
import { useEffect, useRef, useState } from 'preact/hooks'
import { setHomeFront } from '../foreground.js'
import { ACTIVITY_EVENT } from '../conductor/activity.js'
import { WAITING_EVENT } from '../waiting/waiting.js'
import { WaitingItem } from '../waiting/WaitingView.jsx'
import { RequestBanner } from '../requests/RequestCard.jsx'
import { createHomeApi, splitOldAsks, factsLine, greeting, heldThreads, homeAge, liveRequests, movingWords, pruneHome, requestIdOf, visibleNeeds, doneFacts } from './home.js'

const defaultApi = createHomeApi()

/** How often Home looks again on its own (events also reload it). */
export const HOME_REFRESH_MS = 20_000

/**
 * The page, kept fresh: loaded at start, on the waiting list's and the
 * Conductor's events, on coming back to the page, and every HOME_REFRESH_MS
 * while shown.
 */
/** The ids the shell lists now, or null while it is not ready. */
function shellIds(kit) {
  const shell = kit?.store.selectShell?.()
  if (!shell || shell.seq === null) return null
  return new Set(shell.threads.map((t) => t.id))
}

function useHome(api, shown, kit, win = globalThis) {
  const [home, setHome] = useState(null)
  const [, setShellSeq] = useState(0)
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
        // Refused: nothing of it stays on screen, and nothing on it answers.
        if (err?.status === 401 || err?.status === 403) {
          setHomeFront(null)
          setHome(null)
        }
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
    // A new hello (who this is, what they may do): Home starts again from
    // nothing rather than keep what an earlier authority loaded.
    // The shell dropped a chat Home names (deleted, or its machine taken
    // away: a grant change wakes the shell): it goes from Home at once,
    // out of front now, and Home loads again.
    let listed = shellIds(kit)
    const offShell = kit?.store.subscribeShell?.(() => {
      const now = shellIds(kit)
      const dropped = listed && now && [...listed].some((id) => !now.has(id))
      listed = now
      setShellSeq((n) => n + 1) // re-render: what is shown is pruned by the shell now
      if (dropped) {
        // A chat went: out of front now; any answer already on its way is
        // stale (asked moves on) and Home loads again.
        setHomeFront(null)
        asked.current++
        queueMicrotask(load)
      }
    })
    const offIdentity = kit?.watchIdentity?.(() => {
      setHomeFront(null)
      asked.current++
      setHome(null)
      load()
    })
    return () => {
      offShell?.()
      offIdentity?.()
      win.clearInterval?.(every)
      win.removeEventListener?.(WAITING_EVENT, load)
      win.removeEventListener?.(ACTIVITY_EVENT, load)
      win.document?.removeEventListener?.('visibilitychange', onVisible)
    }
  }, [api, shown, kit])
  // Every payload, fresh or kept, is shown only as the shell allows now: a
  // late answer, or one kept while Home was hidden, cannot bring back a chat
  // the shell dropped (Sol on home-d8c0113, 1). Before the shell is ready
  // nothing on Home answers (ready: false).
  const ids = shellIds(kit)
  const view = kit && ids ? pruneHome(home, (id) => ids.has(id)) : home
  return { home: view, ready: !kit || !!ids, error, reload: () => reload.current() }
}

/** Keeps the chats of the request cards Home renders loaded while it is shown. */
function useHeld(kit, threads, shown) {
  const key = threads.join(',')
  useEffect(() => {
    if (!shown || !kit) return undefined
    for (const id of threads) kit.hold(id)
    return () => {
      for (const id of threads) kit.release(id)
    }
  }, [key, shown, kit])
}

/** Home in front for exactly the live requests it renders, while it is shown. */
function useHomeFront(liveIds, shown) {
  const key = liveIds.join(',')
  useEffect(() => {
    setHomeFront(shown ? liveIds : null)
    return () => setHomeFront(null)
  }, [key, shown])
}

function ChatLink({ id, name, openThread }) {
  if (!id || !openThread) return <span class="home-chat">{name}</span>
  return (
    <button type="button" class="home-chat home-link" onClick={() => openThread(id)} title={`Open ${name}`}>
      {name}
    </button>
  )
}

/** An approval or question: the live card from its chat, or its words until that very request is loaded. */
function RequestNeed({ item, kit, now, openThread, live }) {
  return (
    <li class="home-card" data-kind={item.kind}>
      <div class="home-card-meta">
        <span class="home-kind">{item.kind === 'question' ? 'Question' : 'Approval'}</span>
        <ChatLink id={item.chatId} name={item.chatName} openThread={openThread} />
        <span class="home-age">{homeAge(item.at, now)}</span>
      </div>
      {kit && live ? (
        <RequestBanner store={kit.store} threadId={item.chatId} requestId={requestIdOf(item)} ui={kit.requestsUi} takeDraft={null} approval={kit.approval()} session={kit.session} />
      ) : (
        <>
          <p class="home-card-title">{item.title || 'An agent needs you'}</p>
          {item.context ? <div class="home-card-text home-md"><Markdown text={item.context} /></div> : null}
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
      <div class="home-card-text home-md"><Markdown text={item.context || ''} /></div>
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

/**
 * One finished item in "Done today": its title; tapped, what was done and how
 * (the Conductor's words, marked as such) and the hub's facts, loaded once.
 */
function DoneRow({ item, api, openThread }) {
  const [open, setOpen] = useState(false)
  const [detail, setDetail] = useState(null)
  const [error, setError] = useState('')
  const toggle = () => {
    const next = !open
    setOpen(next)
    if (next && !detail && item.id) {
      setError('')
      api.done(item.id).then(setDetail, (err) => setError(err?.message || 'Could not load it.'))
    }
  }
  const panelId = `home-done-${item.id || item.at}`
  return (
    <li class="home-row home-done" data-kind="done" data-open={open ? 'true' : undefined}>
      <button type="button" class="home-done-toggle" aria-expanded={open ? 'true' : 'false'} aria-controls={panelId} onClick={toggle} disabled={!item.id}>
        <span class="home-check" aria-hidden="true">
          ✓
        </span>
        <span class="home-row-text home-done-text">{item.title}</span>
        {item.chatName ? <span class="home-chat">{item.chatName}</span> : null}
      </button>
      {open ? (
        <div class="home-done-detail" id={panelId}>
          {error ? (
            <p class="home-error" role="alert">
              {error}
            </p>
          ) : !detail ? (
            <p class="home-quiet-line">Loading…</p>
          ) : detail.kind === 'goal' ? (
            <>
              {detail.summary ? (
                <div class="home-done-summary">
                  <p class="home-done-by">{detail.summaryBy === 'you' ? 'You wrote, on what was done:' : 'The Conductor, on what was done and how:'}</p>
                  <p class="home-done-text-full">{detail.summary}</p>
                </div>
              ) : (
                <p class="home-quiet-line">No summary was written for this one.</p>
              )}
              {doneFacts(detail) ? <p class="home-done-facts">{doneFacts(detail)}</p> : null}
              {detail.evidence ? <p class="home-done-line">Judged met on: {detail.evidence}</p> : null}
              {detail.done ? <p class="home-done-line">Done when: {detail.done}</p> : null}
              {detail.lastWords ? (
                <details class="home-done-last">
                  <summary>The agent's last message before it was met</summary>
                  <p class="home-done-text-full">{detail.lastWords}</p>
                </details>
              ) : null}
            </>
          ) : (
            <>
              <p class="home-done-line">The question: {detail.question}</p>
              {detail.context ? <p class="home-done-line home-done-context">{detail.context}</p> : null}
              <p class="home-done-line">
                {detail.picked ? 'You picked' : 'You answered'}: {detail.answer}
              </p>
              {detail.relayed && detail.chatName ? <p class="home-done-line">The hub accepted it for delivery to {detail.chatName} as your verified selection.</p> : null}
            </>
          )}
          {item.chatId && openThread ? (
            <button type="button" class="lg-pill-btn home-done-open" onClick={() => openThread(item.chatId)}>
              Open chat
            </button>
          ) : null}
        </div>
      ) : null}
    </li>
  )
}

/**
 * @param {{kit?: object|null, openThread?: ((id: string) => void)|null, shown?: boolean, variant?: 'page'|'phone', api?: object, now?: number}} p
 */
export function HomeView({ kit = null, openThread = null, shown = true, variant = 'page', api = defaultApi, now = Date.now() }) {
  const { home, ready, error, reload } = useHome(api, shown, kit)
  const [showAll, setShowAll] = useState(false)
  const [dropped, setDropped] = useState(() => new Set())
  const allNeeds = home ? home.needs.filter((it) => !dropped.has(it.id)) : []
  // Old plain-text asks are folded away until asked for (they still count).
  const [showOlder, setShowOlder] = useState(false)
  const { recent, older } = splitOldAsks(allNeeds, now)
  const needs = showOlder ? allNeeds : recent
  const shownNeeds = visibleNeeds(needs, showAll)
  const threads = heldThreads(shownNeeds)
  useHeld(kit, threads, shown)
  // Re-render when a held thread's request arrives or changes.
  const [, bump] = useState(0)
  useEffect(() => {
    if (!kit || !threads.length) return undefined
    const offs = threads.map((id) => kit.store.subscribe(id, () => bump((n) => n + 1)))
    return () => offs.forEach((off) => off())
  }, [kit, threads.join(',')])
  const liveIds = kit && ready ? liveRequests(shownNeeds, (id) => kit.store.selectPendingRequest?.(id)) : []
  useHomeFront(liveIds, shown && !!home)

  if (!home) {
    return (
      <section class="home" data-variant={variant} aria-label="Home">
        <p class="home-quiet" role={error ? 'alert' : 'status'}>
          {error || 'Loading…'}
        </p>
      </section>
    )
  }
  const done = (id) => {
    setDropped((s) => new Set(s).add(id))
    reload()
  }
  return (
    <section class="home" data-variant={variant} aria-label="Home">
      <header class="home-head">
        <h1 class="home-greeting">{greeting(new Date(now))}</h1>
        <p class="home-facts">{factsLine({ ...home, needs: allNeeds })}</p>
        {home.brief ? (
          <div class="home-brief">
            <div class="home-brief-text home-md"><Markdown text={home.brief.text} /></div>
            <p class="home-brief-by">
              The Conductor, {homeAge(home.brief.at, now) === 'just now' ? 'just now' : `${homeAge(home.brief.at, now)} ago`}
            </p>
          </div>
        ) : null}
        {error ? (
          <p class="home-error" role="alert">
            {error}
          </p>
        ) : null}
      </header>

      {!ready ? (
        <p class="home-quiet" role="status">
          Connecting…
        </p>
      ) : needs.length || older.length ? (
        <section class="home-section" aria-labelledby="home-needs">
          <h2 class="home-h2" id="home-needs">
            Needs you <span class="home-count">{allNeeds.length}</span>
          </h2>
          <ul class="home-cards">
            {shownNeeds.map((it) =>
              it.kind === 'approval' || it.kind === 'question' ? (
                <RequestNeed key={it.id} item={it} kit={kit} now={now} openThread={openThread} live={liveIds.includes(requestIdOf(it))} />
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
          {older.length && !showOlder ? (
            <button type="button" class="home-more" onClick={() => (setShowOlder(true), setShowAll(true))}>
              Show {older.length} older {older.length === 1 ? 'ask' : 'asks'}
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
              <DoneRow key={`${d.id || d.kind}:${d.at}:${i}`} item={d} api={api} openThread={openThread} />
            ))}
          </ul>
        </section>
      ) : null}

    </section>
  )
}
