// Shared chats (shared.js): the owner's Share sheet; the receiver's "Shared
// with me" group (desktop sidebar and phone Chats) and the shared chat it
// opens, over the main area, fetched through the receiver's own hub.

import './shared.css'
import { createPortal } from 'preact/compat'
import { useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState } from 'preact/hooks'
import { Sheet } from '../sheet/Sheet.jsx'
import { TimelineCtx } from '../timeline/context.js'
import { viewFor } from '../timeline/items.jsx'
import { useFold } from '../projects/ProjectsUI.jsx'
import { listMyAccounts, payerChoices } from '../myaccounts/myaccounts.js'
import {
  activeLinks,
  addShare,
  clientId,
  fetchItems,
  listShares,
  mergeItems,
  newestAt,
  openSharedStore,
  POLL_ITEMS_MS,
  REQUEST_TYPES,
  removeShare,
  ROLE_WORDS,
  sendShared,
  sendAway,
  awayState,
  sendAwayAnswer,
  consentSeat,
  seatWarning,
  shareLine,
  shareProblem,
  sharedHeadLine,
  sharedKey,
  sharedMediaBase,
  sharedStoreOf,
  sharedSub,
  sharedTitle,
  sharedWorking,
  stopShared,
  ownerWord,
  groupShared,
} from './shared.js'

const ShareIcon = () => (
  <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <circle cx="5" cy="6" r="2.2" />
    <circle cx="11.5" cy="5" r="1.8" />
    <path d="M1.5 13.5c.6-2.2 2-3.4 3.5-3.4s2.9 1.2 3.5 3.4M9.6 9.4c.6-.5 1.2-.7 1.9-.7 1.3 0 2.4 1 2.9 2.8" />
  </svg>
)

// ------------------------------------------------------------------ owner

/**
 * The sheet that shares a chat or a project with a person on a linked
 * Papaya, and lists (and removes) its shares.
 * @param {{kind: 'thread'|'project', targetId: string, title: string, onClose: () => void, fetchImpl?: typeof fetch}} p
 */
export function ShareSheet({ kind, targetId, title, onClose, fetchImpl = (...a) => globalThis.fetch(...a) }) {
  const [shares, setShares] = useState(null)
  const [links, setLinks] = useState(null)
  const [linkId, setLinkId] = useState('')
  const [login, setLogin] = useState('')
  const [role, setRole] = useState('viewer')
  const [allowSeat, setAllowSeat] = useState(true)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const reload = () =>
    listShares(kind === 'project' ? { projectId: targetId } : { threadId: targetId }, fetchImpl).then(setShares, (err) => {
      setShares([])
      setError(String(err?.words || 'Could not read the shares.'))
    })
  useEffect(() => {
    reload()
    activeLinks(fetchImpl).then(
      (ls) => {
        setLinks(ls)
        if (ls.length) {
          setLinkId(ls[0].id)
          setLogin(ls[0].owner)
        }
      },
      () => setLinks([]),
    )
  }, [kind, targetId])
  const pickLink = (id) => {
    setLinkId(id)
    const l = links?.find((x) => x.id === id)
    if (l) setLogin(l.owner)
  }
  const add = async (e) => {
    e?.preventDefault?.()
    const problem = shareProblem({ linkId, login, role })
    if (problem) return setError(problem)
    setBusy(true)
    setError('')
    try {
      await addShare({ kind, targetId, linkId, login, role, allowSeat }, fetchImpl)
      await reload()
    } catch (err) {
      setError(String(err?.words || 'That did not work.'))
    }
    setBusy(false)
  }
  const remove = async (id) => {
    setBusy(true)
    setError('')
    try {
      await removeShare(id, fetchImpl)
      await reload()
    } catch (err) {
      setError(String(err?.words || 'That did not work.'))
    }
    setBusy(false)
  }
  return createPortal(
    <Sheet open onClose={onClose} title={`Share “${title}”`} detent={0.8}>
      <div class="share-sheet">
        <section aria-label="Shared with">
          <h3 class="share-h">Shared with</h3>
          {shares === null ? (
            <p class="share-muted">Loading…</p>
          ) : shares.length ? (
            <ul class="share-list">
              {shares.map((s) => (
                <li key={s.id} class="share-item">
                  <span class="share-who">{shareLine(s)}</span>
                  {s.kind === 'project' && kind === 'thread' ? <span class="share-muted"> (through its project)</span> : null}
                  <button type="button" class="share-remove" disabled={busy} aria-label={`Stop sharing with ${s.login}`} onClick={() => remove(s.id)}>
                    Remove
                  </button>
                </li>
              ))}
            </ul>
          ) : (
            <p class="share-muted">Not shared with anyone yet.</p>
          )}
        </section>
        <section aria-label="Share with someone">
          <h3 class="share-h">Share with someone</h3>
          {links === null ? (
            <p class="share-muted">Loading who you can share with…</p>
          ) : !links.length ? (
            <p class="share-muted" role="note">
              Add a teammate in Settings &gt; Team, or link a Papaya in Settings &gt; Linked Papayas.
            </p>
          ) : (
            <form class="share-form" onSubmit={add}>
              <label class="share-field">
                <span>Share with</span>
                <select value={linkId} onChange={(e) => pickLink(e.currentTarget.value)}>
                  {links.map((l) => (
                    <option key={l.id} value={l.id}>
                      {l.label}
                    </option>
                  ))}
                </select>
              </label>
              <label class="share-field">
                <span>Their login</span>
                <input type="text" value={login} autocomplete="off" spellcheck={false} onInput={(e) => setLogin(e.currentTarget.value)} />
              </label>
              <fieldset class="share-roles">
                <legend>Role</legend>
                {['viewer', 'collaborator'].map((r) => (
                  <label key={r} class="share-role">
                    <input type="radio" name="share-role" value={r} checked={role === r} onChange={() => setRole(r)} />
                    <span class="share-role-name">{ROLE_WORDS[r].label}</span>
                    <span class="share-muted">{ROLE_WORDS[r].hint}</span>
                  </label>
                ))}
              </fieldset>
              {role === 'collaborator' && String(linkId).startsWith('local:') ? (
                <label class="share-field share-seat">
                  <input type="checkbox" checked={allowSeat} onChange={(e) => setAllowSeat(e.currentTarget.checked)} />
                  <span>They may answer on their own account (paid by them, on your machine); otherwise your quota</span>
                </label>
              ) : null}
              <button type="submit" class="lg-pill-btn share-add" disabled={busy}>
                {busy ? 'Sharing…' : 'Share'}
              </button>
            </form>
          )}
          {error ? (
            <p class="share-error" role="alert">
              {error}
            </p>
          ) : null}
        </section>
      </div>
    </Sheet>,
    document.body,
  )
}

/**
 * The Share sheet's state for a sidebar or a chat: open it for a chat or a
 * project; sheet is what to render.
 */
export function useShareSheet() {
  const [open, setOpen] = useState(null) // {kind, targetId, title}
  return {
    sheet: open ? <ShareSheet {...open} onClose={() => setOpen(null)} /> : null,
    shareChat: (id, title) => setOpen({ kind: 'thread', targetId: id, title: title || 'this chat' }),
    shareProject: (p) => setOpen({ kind: 'project', targetId: p.id, title: p.name }),
  }
}

// --------------------------------------------------------------- receiver

/** The chats shared with this person, kept current. */
export function useSharedChats(store = sharedStoreOf()) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => store.subscribe(bump), [store])
  return store.list()
}

/** The shared chat open in this page, kept current. */
export function useOpenShared(store = openSharedStore()) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => store.subscribe(bump), [store])
  return store.get()
}

/**
 * "Shared with me": the chats people shared with this person from their
 * Papayas, under one heading that folds. Nothing when there are none.
 * @param {{phone?: boolean}} p
 */
export function SharedGroup({ phone = false }) {
  const chats = useSharedChats()
  const open = useOpenShared()
  const [folded, toggle] = useFold('__shared')
  if (!chats.length) return null
  return (
    <section class="nav-shared-group" data-phone={phone ? 'true' : undefined} aria-label="Shared with me">
      <button type="button" class="nav-shelf-head nav-shared-head" aria-expanded={folded ? 'false' : 'true'} onClick={toggle}>
        <span class="nav-chevron" aria-hidden="true">
          {folded ? '›' : '⌄'}
        </span>
        <ShareIcon />
        <span class="nav-project-title">Shared with me</span>
        <span class="nav-shelf-count">{chats.length}</span>
      </button>
      {folded ? null : (
        <ul class={phone ? 'ph-list nav-shared-list' : 'nav-list nav-shared-list'}>
          {groupShared(chats).flatMap((g) => [
            g.project ? (
              <li key={`g:${g.key}`} class="shared-project-head">
                <span aria-hidden="true">▸</span> {g.project}
                <span class="shared-project-owner"> · {ownerWord(g.owner)}'s project</span>
              </li>
            ) : null,
            ...g.chats.map((c) => {
            const key = sharedKey(c)
            const here = open && sharedKey(open) === key
            return (
              <li key={key}>
                <button type="button" class="shared-row" data-status={c.status} aria-current={here ? 'page' : undefined} onClick={() => openSharedStore().set(c)}>
                  <span class="shared-row-top">
                    <span class="shared-dot" data-status={c.status} aria-hidden="true" />
                    <span class="shared-row-title">{sharedTitle(c)}</span>
                    <span class="shared-role" data-role={c.role}>
                      {ROLE_WORDS[c.role].label}
                    </span>
                  </span>
                  <span class="shared-row-sub">{sharedSub(c)}</span>
                </button>
              </li>
            )
          }),
          ])}
        </ul>
      )}
    </section>
  )
}

// What a shared chat's rows read from the timeline's context: no store of
// this page holds the owner's chat, so the item views get a stand-in that
// names it, and the media path under which its files are fetched.
function sharedCtx(c, toggle) {
  const thread = { id: sharedKey(c), name: sharedTitle(c), owner: c.owner }
  const store = {
    subscribe: () => () => {},
    selectThreadState: () => ({ runs: [], gen: 0 }),
    selectThread: () => thread,
    selectEntry: () => null,
  }
  return { store, threadId: thread.id, toggle, isFresh: () => false, loadItem: null, requestsUi: null, takeDraft: null, putBack: null, filesOn: true, mediaBase: sharedMediaBase(c) }
}

/** A request card of the owner's chat, read-only: only the owner answers. */
function WaitingRequest({ entry, owner }) {
  const done = entry.status && entry.status !== 'pending' && entry.status !== 'waiting'
  const what = entry.type === 'question' ? 'a question' : entry.type === 'plan' ? 'a plan' : 'an approval'
  return <p class="chat-notice shared-request">{done ? `The agent asked ${ownerWord(owner)} ${what}; answered.` : `Waiting for ${ownerWord(owner)} to answer (${what}).`}</p>
}

/**
 * A chat shared with this person: its items, fetched through this hub from
 * the owner's every POLL_ITEMS_MS while open; for a collaborator a composer
 * and Stop.
 * @param {{chat: object, onBack?: () => void, fetchImpl?: typeof fetch}} p
 */
export function SharedChat({ chat, onBack = null, fetchImpl = (...a) => globalThis.fetch(...a) }) {
  const [items, setItems] = useState([])
  const [thread, setThread] = useState({ status: chat.status })
  const [error, setError] = useState('')
  const [loaded, setLoaded] = useState(false)
  const [text, setText] = useState('')
  const [sending, setSending] = useState(false)
  const [sendError, setSendError] = useState('')
  const [opened, setOpened] = useState(() => new Set())
  const held = useRef([])
  const scroller = useRef(null)
  const stick = useRef(true)
  const key = sharedKey(chat)
  useEffect(() => {
    let live = true
    let timer = null
    held.current = []
    setItems([])
    setLoaded(false)
    setError('')
    const tick = async () => {
      try {
        const { thread: t, items: got } = await fetchItems(chat, newestAt(held.current), fetchImpl)
        if (!live) return
        held.current = mergeItems(held.current, got)
        setItems(held.current)
        setThread((old) => ({ ...old, ...t }))
        setLoaded(true)
        setError('')
      } catch (err) {
        if (!live) return
        setLoaded(true)
        setError(String(err?.words || 'Could not reach the chat.'))
      }
      if (live) timer = setTimeout(tick, POLL_ITEMS_MS)
    }
    tick()
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [key])
  // Follows the newest while the person is at the bottom.
  useLayoutEffect(() => {
    const el = scroller.current
    if (el && stick.current) el.scrollTop = el.scrollHeight
  }, [items])
  const toggle = (k) =>
    setOpened((s) => {
      const n = new Set(s)
      if (n.has(k)) n.delete(k)
      else n.add(k)
      return n
    })
  const ctx = useMemo(() => sharedCtx(chat, toggle), [key])
  const collab = chat.role === 'collaborator'
  const working = sharedWorking(thread.status)
  // Whose quota answers (P1): the owner's, or one of your own accounts, for
  // a chat shared on this same Papaya.
  const [mine, setMine] = useState([])
  const [payer, setPayer] = useState('')
  useEffect(() => {
    if (!collab || chat.link !== 'local' || !chat.seatAllowed) return
    listMyAccounts(fetchImpl).then(setMine, () => setMine([]))
  }, [key])
  const choices = payerChoices(mine)
  // A chat on someone else's Papaya: answer here with your own model (P2).
  const awayable = collab && chat.link !== 'local'
  const [awayOn, setAwayOn] = useState(false)
  const [awayNote, setAwayNote] = useState('')
  const [awayAuto, setAwayAuto] = useState(false)
  const [away, setAway] = useState(null) // her latest away turn, while it matters
  useEffect(() => {
    if (!away || (away.status !== 'running' && away.status !== 'pending')) return
    const t = setInterval(() => {
      awayState(chat, fetchImpl).then((st) => {
        setAway(st)
        if (st.status === 'sent') setAwayNote('Sent to the chat.')
        if (st.status === 'failed') setAwayNote('Your Papaya could not answer it.')
      }, () => {})
    }, 2000)
    return () => clearInterval(t)
  }, [away?.status, key])
  const [consented, setConsented] = useState(false)
  const [asking, setAsking] = useState(false)
  const send = async (e) => {
    e?.preventDefault?.()
    const t = text.trim()
    if (!t || sending) return
    if (awayable && awayOn) {
      setSending(true)
      setSendError('')
      try {
        await sendAway(chat, t, fetchImpl, awayAuto)
        setText('')
        setAway({ status: 'running' })
        setAwayNote(awayAuto ? 'Answering on your Papaya; it is sent to the chat when done (unless it used a tool).' : 'Answering on your Papaya; you read the answer here before it is sent.')
      } catch (err) {
        setSendError(String(err?.words || err?.message || 'Not sent.'))
      }
      setSending(false)
      return
    }
    const driver = choices.find((c) => c.key === payer)?.driver ?? null
    if (driver && !(consented || thread.seatConsented || chat.seatConsented)) {
      // Her own sign-in on someone else's machine: she agrees first (P1).
      setAsking(true)
      return
    }
    setSending(true)
    setSendError('')
    try {
      await sendShared(chat, t, clientId(), fetchImpl, driver)
      setText('')
    } catch (err) {
      setSendError(String(err?.words || 'Not sent.'))
    }
    setSending(false)
  }
  const stop = async () => {
    setSendError('')
    try {
      await stopShared(chat, fetchImpl)
    } catch (err) {
      setSendError(String(err?.words || 'Could not stop it.'))
    }
  }
  const title = thread.name || thread.title || sharedTitle(chat)
  return (
    <section class="shared-chat chat" data-shared={key} aria-label={`Shared chat ${title}`}>
      <header class="shared-head">
        {onBack ? (
          <button type="button" class="chat-btn shared-back" aria-label="Back" onClick={onBack}>
            ‹
          </button>
        ) : null}
        <div class="shared-head-text">
          <h2 class="shared-title">{title}</h2>
          <p class="shared-sub">{sharedHeadLine({ ...chat, ...(thread?.agent ? { agent: thread.agent, model: thread.model } : {}) })}</p>
        </div>
        <span class="shared-dot" data-status={thread.status} title={thread.status} aria-hidden="true" />
      </header>
      <div
        class="shared-scroll"
        ref={scroller}
        onScroll={(e) => {
          const el = e.currentTarget
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80
        }}
      >
        {!loaded ? <p class="share-muted shared-wait">Loading…</p> : null}
        {loaded && !items.length && !error ? <p class="share-muted shared-wait">Nothing in this chat yet.</p> : null}
        <TimelineCtx.Provider value={ctx}>
          <ol class="shared-items">
            {items.map((it) => {
              const View = REQUEST_TYPES.has(it.type) ? null : viewFor(it.type)
              return (
                <li key={it.id} class="chat-row" data-type={it.type}>
                  {View ? <View entry={it} row={{ open: opened.has(`s:${it.id}`) }} /> : <WaitingRequest entry={it} owner={chat.owner} />}
                </li>
              )
            })}
          </ol>
        </TimelineCtx.Provider>
        {error ? (
          <p class="share-error" role="alert">
            {error}
          </p>
        ) : null}
      </div>
      {collab ? (
        <form class="shared-composer" onSubmit={send}>
          <textarea
            class="shared-input"
            rows={2}
            placeholder={`Message ${title}`}
            aria-label={`Message ${title}`}
            value={text}
            onInput={(e) => setText(e.currentTarget.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) send(e)
            }}
          />
          <div class="shared-actions">
            {awayable ? (
              <label class="shared-away">
                <input type="checkbox" checked={awayOn} onChange={(e) => setAwayOn(e.currentTarget.checked)} />
                <span>Answer on my Papaya with my own model</span>
              </label>
            ) : null}
            {awayable && awayOn ? (
              <label class="shared-away">
                <input type="checkbox" checked={awayAuto} onChange={(e) => setAwayAuto(e.currentTarget.checked)} />
                <span>Send the answer without asking me</span>
              </label>
            ) : null}
            {choices.length > 1 ? (
              <label class="shared-payer">
                <span class="chat-sr">Answer with</span>
                <select value={payer} onChange={(e) => setPayer(e.currentTarget.value)} aria-label="Answer with">
                  {choices.map((c) => (
                    <option key={c.key} value={c.key}>
                      {c.label}
                    </option>
                  ))}
                </select>
              </label>
            ) : null}
            {working ? (
              <button type="button" class="lg-pill-btn shared-stop" onClick={stop}>
                Stop
              </button>
            ) : null}
            <button type="submit" class="lg-pill-btn shared-send" disabled={sending || !text.trim()}>
              {sending ? 'Sending…' : 'Send'}
            </button>
          </div>
          {awayNote ? <p class="share-muted">{awayNote}</p> : null}
          {away?.status === 'ready' ? (
            <div class="shared-away-ready" role="region" aria-label="Your Papaya's answer">
              <p class="share-muted">
                Your Papaya's answer ({away.model}){away.usedTools ? ' — it used a tool; read it before sending' : ''}:
              </p>
              <div class="shared-away-answer">{away.answer}</div>
              <button
                type="button"
                class="lg-pill-btn"
                onClick={() =>
                  sendAwayAnswer(chat, away.lease, fetchImpl).then(
                    () => (setAway({ ...away, status: 'sent' }), setAwayNote('Sent to the chat.')),
                    (err) => setSendError(String(err?.words || err?.message || 'Not sent.')),
                  )
                }
              >
                Send to {ownerWord(chat.owner)}'s chat
              </button>
              <button type="button" class="lg-pill-btn" onClick={() => (setAway(null), setAwayNote('Not sent.'))}>
                Discard
              </button>
            </div>
          ) : null}
          {asking ? (
            <div class="shared-seat-ask" role="alertdialog" aria-label="Use your own account here?">
              <p>{seatWarning(ownerWord(chat.owner))}</p>
              <button
                type="button"
                class="lg-pill-btn"
                onClick={async () => {
                  try {
                    await consentSeat(chat, true, fetchImpl)
                    setConsented(true)
                    setAsking(false)
                  } catch (err) {
                    setSendError(String(err?.words || 'Not recorded.'))
                    setAsking(false)
                  }
                }}
              >
                I agree
              </button>
              <button type="button" class="lg-pill-btn" onClick={() => (setAsking(false), setPayer(''))}>
                Use their quota
              </button>
            </div>
          ) : null}
          {sendError ? (
            <p class="share-error" role="alert">
              {sendError}
            </p>
          ) : null}
        </form>
      ) : (
        <p class="shared-readonly">You can view this chat; {ownerWord(chat.owner)} shared it read-only.</p>
      )}
    </section>
  )
}

/**
 * The open shared chat, over the main area (a desktop: beside the sidebar;
 * a phone: the whole screen). Opening anything else in the sidebar closes it.
 */
export function SharedChatLayer() {
  const open = useOpenShared()
  const [box, setBox] = useState(null)
  useLayoutEffect(() => {
    if (!open) return
    const place = () => {
      const phone = globalThis.matchMedia?.('(max-width: 767px)')?.matches
      const stack = document.getElementById('stack')
      const r = !phone && stack ? stack.getBoundingClientRect() : null
      setBox(r && r.width > 200 ? { left: r.left, top: r.top, width: r.width, height: r.height } : null)
    }
    place()
    globalThis.addEventListener('resize', place)
    // Anything else opened from the sidebar, the rail or the phone's lists takes the main area back.
    const away = (e) => {
      const t = e.target
      if (!(t instanceof Element) || t.closest('.nav-shared-group, .shared-layer, .sheet-layer, [role="dialog"]')) return
      if (t.closest('#side .nav-card, #side .nav-slim, #rail, .ph-row, .nav-project-head, .nav-new, .ph-tabbar, .home-host')) openSharedStore().set(null)
    }
    document.addEventListener('click', away, true)
    return () => {
      globalThis.removeEventListener('resize', place)
      document.removeEventListener('click', away, true)
    }
  }, [open])
  if (!open) return null
  const style = box ? `left:${box.left}px;top:${box.top}px;width:${box.width}px;height:${box.height}px` : ''
  return createPortal(
    <div class="shared-layer" data-full={box ? undefined : 'true'} style={style}>
      <SharedChat key={sharedKey(open)} chat={open} onBack={() => openSharedStore().set(null)} />
    </div>,
    document.body,
  )
}
