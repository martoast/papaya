// Home (Alex, 2026-12-10, after a friend's Glasshouse): the first page the
// person lands on. A greeting with one line of facts and the Conductor's
// latest brief (its words, with when it wrote them); then what needs them,
// answered right on the card (an approval or a question with the same card
// as in its chat; a decision with its options); then what is moving, what
// looks stuck and what the Conductor is doing about it, and what got done
// today; and a box to ask the Conductor. Facts: home.js (the hub's).
//
// An approval or question card here answers as it would in its chat: while
// Home is in front, exactly the requests whose live cards it renders count
// as in front (foreground.js setHomeFront; never another request of the
// chat, nor a card below "Show all"), and their threads are kept loaded so
// the card is the live request (index.js homeKit).

import './home.css'
import { useEffect, useRef, useState } from 'preact/hooks'
import { setHomeFront } from '../foreground.js'
import { ACTIVITY_EVENT } from '../conductor/activity.js'
import { WAITING_EVENT } from '../waiting/waiting.js'
import { WaitingItem } from '../waiting/WaitingView.jsx'
import { RequestBanner } from '../requests/RequestCard.jsx'
import { askMaySend, createHomeApi, factsLine, greeting, heldThreads, homeAge, liveRequests, movingWords, pruneHome, requestIdOf, visibleNeeds } from './home.js'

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

/**
 * The unresolved message to the Conductor in the page's shared outbox, if
 * any (sending, or its outcome unknown): Home sends nothing more while there
 * is one, whichever Home (or the Conductor's chat) sent it (Sol on
 * home-d8c0113, 2).
 */
function unresolvedTo(kit, conductorId) {
  if (!kit || !conductorId) return null
  const list = kit.outbox.list(conductorId) ?? []
  return [...list].reverse().find((e) => e.status !== 'sent') ?? null
}

/** The box at the foot: a message to the Conductor, sent like one typed in its chat (the shared outbox), its state as the outbox has it. */
function AskConductor({ kit, conductorId, openThread }) {
  const [text, setText] = useState('')
  const [mine, setMine] = useState(null) // clientId this box sent, for "Sent"
  const [note, setNote] = useState('') // '' | sent | failed
  const [, bump] = useState(0)
  useEffect(() => {
    if (!kit || !conductorId) return undefined
    return kit.outbox.subscribe(conductorId, () => bump((n) => n + 1))
  }, [kit, conductorId])
  const open = unresolvedTo(kit, conductorId)
  // What became of this box's own send, as the outbox recorded it (not
  // inferred from its entry going: a sent entry is pruned as soon as its
  // item arrives): sent clears the words; refused or dropped keeps them.
  useEffect(() => {
    if (!kit || !mine || !conductorId) return
    const how = kit.outbox.outcome?.(mine) || ((kit.outbox.list(conductorId) ?? []).find((x) => x.clientId === mine)?.status === 'sent' ? 'sent' : '')
    if (how === 'sent') {
      setNote('sent')
      setText('')
      setMine(null)
    } else if (how) {
      // Only a refusal is "not sent"; dropped or withdrawn may have arrived.
      setNote(how === 'refused' ? 'failed' : 'ended')
      setMine(null)
    }
  })
  if (!kit || !conductorId) return null
  const state = open ? (open.status === 'sending' ? 'sending' : 'unsure') : note
  const send = (e) => {
    e.preventDefault()
    const t = text.trim()
    if (!askMaySend(state, t) || unresolvedTo(kit, conductorId)) return
    const entry = kit.outbox.send(conductorId, t)
    if (!entry) {
      setNote('failed')
      return
    }
    setNote('')
    setMine(entry.clientId)
  }
  // Unsure: the outbox is finding out (its receipt); it may have arrived, so
  // nothing is sent again from here: the Conductor's chat offers what to do.
  const words = { sending: 'Sending…', unsure: 'Not sure it arrived. Open the Conductor to see, and send again from there if it did not', failed: 'Not sent. Your words are still here.', ended: 'Not known whether it arrived. Open the Conductor to see', sent: 'Sent. Open the Conductor' }[state]
  const blocked = state === 'sending' || state === 'unsure'
  return (
    <form class="home-ask" onSubmit={send}>
      <input
        type="text"
        class="home-ask-input"
        placeholder="Ask the Conductor anything…"
        aria-label="Ask the Conductor"
        value={text}
        disabled={blocked}
        onInput={(e) => (setText(e.currentTarget.value), setNote(''))}
      />
      <button type="submit" class="lg-pill-btn lg-pill-primary" disabled={!askMaySend(state, text)}>
        Send
      </button>
      {words ? (
        <button type="button" class="home-link home-ask-sent" data-state={state} onClick={() => openThread?.(conductorId)} role="status">
          {words}
        </button>
      ) : null}
    </form>
  )
}

/**
 * @param {{kit?: object|null, openThread?: ((id: string) => void)|null, shown?: boolean, variant?: 'page'|'phone', api?: object, now?: number}} p
 */
export function HomeView({ kit = null, openThread = null, shown = true, variant = 'page', api = defaultApi, now = Date.now() }) {
  const { home, ready, error, reload } = useHome(api, shown, kit)
  const [showAll, setShowAll] = useState(false)
  const [dropped, setDropped] = useState(() => new Set())
  const needs = home ? home.needs.filter((it) => !dropped.has(it.id)) : []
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
        <p class="home-facts">{factsLine({ ...home, needs })}</p>
        {home.brief ? (
          <div class="home-brief">
            <p class="home-brief-text">{home.brief.text}</p>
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
      ) : needs.length ? (
        <section class="home-section" aria-labelledby="home-needs">
          <h2 class="home-h2" id="home-needs">
            Needs you <span class="home-count">{needs.length}</span>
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

      {ready ? <AskConductor kit={kit} conductorId={home.conductorId} openThread={openThread} /> : null}
    </section>
  )
}
