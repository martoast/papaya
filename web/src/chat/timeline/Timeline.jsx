// The timeline (package U2): items -> rows (rows.js), one component per row,
// folding, the scroll rules (scroll.js), earlier turns on request.
//
// Rows are memoized by identity: the builder hands back the same object for a
// row whose inputs did not change, and an item row subscribes to its own entry,
// so a streaming answer re-renders only its own row.

import './timeline.css'
import { HumanChecks } from '../humancheck/HumanCheck.jsx'
import { Component } from 'preact'
import { useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState } from 'preact/hooks'
import { createRowBuilder } from '../rows.js'
import { createScroller } from '../scroll.js'
import { phoneSubtitle } from '../header/header.js'
import { threadMachineName } from '../machineName.js'
import { Elapsed, Spinner, Toggle, useDelayed } from './bits.jsx'
import { TimelineCtx } from './context.js'
import { attachmentUrl, SentReply, viewFor } from './items.jsx'
import { ReplyGestures } from '../reply/ReplyGestures.jsx'
import { replies } from '../reply/reply.js'
import { ProviderMark } from '../composer/Composer.jsx'
import { agentName, providerOf } from './agentWords.js'

const EMPTY = Object.freeze([])
// Initial row window rendered on frame 1 when opening a long thread so first
// paint stays O(1); earlier rows backfill on subsequent animation frames.
// A phone fits fewer rows. Paint the newest messages before formatting
// older markdown, keeping the same snapshot and scroll anchors.
const INITIAL_WINDOW = 24
const PHONE_WINDOW = 10
const CHUNK_SIZE = 48
const selectEntries = (store, id) => store.selectTimeline(id)
const selectThread = (store, id) => store.selectThread(id)
const selectRuns = (store, id) => store.selectThreadState(id)?.runs ?? EMPTY
const selectCursor = (store, id) => store.selectThreadState(id)?.historyCursor ?? null
const selectLoaded = (store, id) => store.selectThreadState(id) !== null
const selectClosed = (store, id) => store.selectThreadState(id)?.closed ?? null
const selectGen = (store, id) => store.selectThreadState(id)?.gen ?? 0

const CLOSED_WORDS = {
  forbidden: 'You no longer have access to this thread.',
  not_found: 'This thread no longer exists.',
}

/** Reads one value from the store; re-renders only when it changes. */
export function useThreadValue(store, threadId, select) {
  const [, rerender] = useReducer((n) => n + 1, 0)
  const value = select(store, threadId)
  const last = useRef(value)
  last.current = value
  useEffect(() => {
    const check = () => {
      if (select(store, threadId) !== last.current) rerender()
    }
    const off = store.subscribe(threadId, check)
    check()
    return off
  }, [store, threadId, select])
  return value
}

class ItemRow extends Component {
  constructor(props) {
    super(props)
    const { ctx, id } = props
    this.state = { entry: ctx.store.selectEntry(ctx.threadId, id) }
    this.fresh = ctx.isFresh(id)
    this.update = () => {
      const entry = this.props.ctx.store.selectEntry(this.props.ctx.threadId, this.props.id)
      if (entry && entry !== this.state.entry) this.setState({ entry })
    }
  }

  componentDidMount() {
    this.off = this.props.ctx.store.subscribe(this.props.ctx.threadId, this.update)
    this.update()
  }

  componentWillUnmount() {
    this.off()
  }

  shouldComponentUpdate(props, state) {
    return state.entry !== this.state.entry || props.row !== this.props.row || props.ctx !== this.props.ctx
  }

  render() {
    const { entry } = this.state
    const { row } = this.props
    if (!entry) return null
    const View = viewFor(entry.type)
    const sender = entry.payload?.sender?.kind
    return (
      <li
        class={this.fresh ? 'chat-row chat-row-new' : 'chat-row'}
        data-row-key={row.key}
        data-item-id={entry.id}
        data-type={entry.type}
        data-status={entry.status}
        data-depth={row.depth || undefined}
        data-sender={sender && sender !== 'human' ? sender : undefined}
        data-streaming={entry.overlay || entry.streaming ? 'true' : undefined}
      >
        <View entry={entry} row={row} />
      </li>
    )
  }
}

function FoldRow({ row, ctx }) {
  // Nothing under it (a stopped text-only turn): the outcome alone, not a toggle.
  if (!row.count) {
    return (
      <li class="chat-row chat-fold chat-fold-plain" data-row-key={row.key} data-depth={row.depth || undefined}>
        <span class="chat-fold-outcome">{row.label}</span>
      </li>
    )
  }
  return (
    <li class="chat-row chat-fold" data-row-key={row.key} data-depth={row.depth || undefined}>
      <Toggle open={row.open} onToggle={() => ctx.toggle(row.key)} label={`${row.label}, ${row.count} step${row.count === 1 ? '' : 's'}`}>
        <span>{row.label}</span>
      </Toggle>
    </li>
  )
}

function GroupRow({ row, ctx }) {
  return (
    <li class="chat-row chat-group" data-row-key={row.key} data-depth={row.depth || undefined}>
      <Toggle open={row.open} onToggle={() => ctx.toggle(row.key)} class="chat-work-line">
        <span>{row.label}</span>
        {row.failed ? <span class="chat-mark chat-mark-failed">· {row.failed} failed</span> : null}
      </Toggle>
    </li>
  )
}

// Which agent answered this turn, once the thread has had more than one.
function ByRow({ row }) {
  return (
    <li class="chat-row chat-by" data-row-key={row.key} data-provider={row.provider}>
      <ProviderMark provider={row.provider} size={12} />
      <span>{row.label}</span>
    </li>
  )
}

// A switch the person chose that takes effect with their next message
// (thread.set agent/account; docs/chat/19-providers.md 19.8).
function SwitchPending({ thread }) {
  if (!thread?.switchAgent) return null
  const to = { agent: thread.switchAgent, model: thread.switchModel }
  return (
    <li class="chat-row chat-switch-pending" data-provider={providerOf(to.agent)} role="status">
      <div class="chat-divider">
        <span>
          <ProviderMark provider={providerOf(to.agent)} size={12} /> Continues with {agentName(to)} on your next message
        </span>
      </div>
    </li>
  )
}

function WorkingRow({ row }) {
  return (
    <li class="chat-row chat-working" data-row-key={row.key} role="status">
      <Spinner />
      <span class="chat-muted">
        Working for {row.since ? <Elapsed since={row.since} /> : '…'}
      </span>
    </li>
  )
}

function Row({ row, ctx }) {
  switch (row.kind) {
    case 'item':
      return <ItemRow id={row.id} row={row} ctx={ctx} />
    case 'fold':
      return <FoldRow row={row} ctx={ctx} />
    case 'group':
      return <GroupRow row={row} ctx={ctx} />
    case 'working':
      return <WorkingRow row={row} />
    case 'by':
      return <ByRow row={row} />
    default:
      return null
  }
}

// Skips a row whose object did not change.
class MemoRow extends Component {
  shouldComponentUpdate(props) {
    return props.row !== this.props.row || props.ctx !== this.props.ctx
  }
  render() {
    return <Row row={this.props.row} ctx={this.props.ctx} />
  }
}

class MemoChunk extends Component {
  shouldComponentUpdate(next) {
    if (next.ctx !== this.props.ctx || next.rows.length !== this.props.rows.length) return true
    for (let i = 0; i < next.rows.length; i++) {
      if (next.rows[i] !== this.props.rows[i]) return true
    }
    return false
  }
  render({ rows, ctx }) {
    return rows.map((row) => <MemoRow key={row.key} row={row} ctx={ctx} />)
  }
}

function EarlierTurns({ store, threadId, cursor, gen, loadHistory, scroller, scrollEl }) {
  const [phase, setPhase] = useState('idle')
  const loading = useDelayed(phase === 'loading' ? 'Loading…' : null)
  const pending = useRef(false)
  const load = () => {
    if (pending.current) return
    pending.current = true
    setPhase('loading')
    loadHistory(threadId, cursor).then(
      (page) => {
        pending.current = false
        scroller.current?.holdPosition()
        store.applyHistory(threadId, page, cursor, gen)
        setPhase('idle')
      },
      () => {
        pending.current = false
        setPhase('failed')
      },
    )
  }
  // Fetch only on the way up. Opening the chat and anchoring a prepended
  // page must not cause another automatic download.
  useEffect(() => {
    const el = scrollEl.current
    if (!el || !cursor || !loadHistory || phase !== 'idle' || !matchMedia('(max-width: 767px)').matches) return
    let previous = el.scrollTop
    const onScroll = () => {
      const top = el.scrollTop
      if (top < previous && top < 300 && el.dataset.following === 'false') load()
      previous = top
    }
    el.addEventListener('scroll', onScroll, { passive: true })
    return () => el.removeEventListener('scroll', onScroll)
  }, [threadId, cursor, gen, loadHistory, phase])
  if (!cursor || !loadHistory) return null
  return (
    <div class="chat-earlier">
      <button type="button" class="chat-link" disabled={phase === 'loading'} onClick={load}>
        {phase === 'failed' ? "Couldn't load. Click to retry." : loading ?? 'Load earlier turns'}
      </button>
    </div>
  )
}

const foldKeysOf = (rows, runId) => rows.filter((r) => r.kind === 'fold' && r.runId === runId).map((r) => r.key)

const NO_PENDING = Object.freeze([])

function usePending(outbox, threadId) {
  const [list, setList] = useState(() => outbox?.list(threadId) ?? NO_PENDING)
  useEffect(() => {
    if (!outbox) return
    setList(outbox.list(threadId))
    return outbox.subscribe(threadId, () => setList(outbox.list(threadId)))
  }, [outbox, threadId])
  return list
}

// A message on its way: shown in the same paint that clears the composer. An
// attempt whose outcome is not known stays here, marked, and is never sent
// again from here (outbox.js).
const PENDING_WORDS = {
  unknown: 'May not have been sent.',
  checking: 'May not have been sent. Checking…',
  uncertain: 'Papaya has no record of it any more. It may have been sent: check the thread before sending it again.',
}

function PendingRow({ entry, outbox, closed, canDecide }) {
  const sending = useDelayed(entry.status === 'sending' ? 'Sending…' : null)
  const open = PENDING_WORDS[entry.status]
  return (
    <li class="chat-row chat-pending" data-row-key={`p:${entry.clientId}`} data-status={entry.status}>
      <div class="chat-user">
        <div class="chat-bubble">
          <SentReply quote={entry.reply} />
          <div class="chat-bubble-body chat-md-plain">{entry.text}</div>
        </div>
        {open ? (
          <span class="chat-pending-unknown" role="status">
            <span class="chat-meta">{open}</span>
            {closed ? null : entry.status === 'uncertain' && entry.answered && canDecide ? (
              <>
                <button type="button" class="chat-link" data-tip="Sends it as a new message. It may already have arrived." onClick={() => outbox.sendAgain(entry.threadId, entry.clientId)}>
                  Send again
                </button>
                <button type="button" class="chat-link" onClick={() => outbox.edit(entry.threadId, entry.clientId)}>
                  Edit
                </button>
              </>
            ) : entry.copied ? (
              <span class="chat-meta">Copy kept in the composer.</span>
            ) : entry.status === 'checking' ? null : (
              <button
                type="button"
                class="chat-link"
                onClick={() => outbox.keepCopy(entry.threadId, entry.clientId)}
                data-tip="Puts a copy in the composer. This attempt stays until Papaya can say what became of it."
              >
                Keep as draft copy
              </button>
            )}
          </span>
        ) : (
          <span class="chat-meta">{sending ?? ''}</span>
        )}
      </div>
    </li>
  )
}

const isHumanTurn = (e) => e.type === 'user_message' && (!e.payload?.sender || e.payload.sender.kind === 'human') && e.payload?.intent !== 'steer'

/**
 * @param {{store: object, threadId: string, loadItem?: Function, loadHistory?: Function}} props
 */
export function Timeline({ store, threadId, loadItem = null, loadHistory = null, outbox = null, requestsUi = null, drafts = null, phase = 'open', caps = null, session = null }) {
  // Send again and Edit on an uncertain attempt need the hub to answer command.status.
  const canDecide = caps?.commandStatus === true
  const pending = usePending(outbox, threadId)
  const thread = useThreadValue(store, threadId, selectThread)
  const entries = useThreadValue(store, threadId, selectEntries)
  const runs = useThreadValue(store, threadId, selectRuns)
  const cursor = useThreadValue(store, threadId, selectCursor)
  const loaded = useThreadValue(store, threadId, selectLoaded)
  const closed = useThreadValue(store, threadId, selectClosed)
  const gen = useThreadValue(store, threadId, selectGen)
  // The connection is said once, in the header (connectionState.js).
  const loading = null

  const [open, setOpen] = useState(() => new Set())
  const build = useMemo(createRowBuilder, [])
  const rows = build(entries, runs, open)
  // Render only the latest INITIAL_WINDOW rows on initial mount/switch so long
  // chats paint in O(1) time, then backfill earlier rows one fixed CHUNK_SIZE
  // MemoChunk per animation frame (newest-first, closest to the viewport first).
  // Fixed sibling chunk slots let Preact skip already-mounted chunks in O(1),
  // bounding per-frame work and keeping input responsive during backfill.
  const initialWindow = useRef(matchMedia('(max-width: 767px)').matches ? PHONE_WINDOW : INITIAL_WINDOW).current
  const winKey = `${threadId}:${gen}`
  const [backfill, setBackfill] = useState({ key: winKey, tailKey: null, revealed: 0, done: false })
  const active = backfill.key === winKey ? backfill : { key: winKey, tailKey: null, revealed: 0, done: false }
  let splitIdx = 0
  if (loaded) {
    if (active.tailKey !== null) {
      const idx = rows.findIndex((r) => r.key === active.tailKey)
      if (idx > 0) splitIdx = idx
    } else if (!active.done && rows.length > initialWindow) {
      splitIdx = rows.length - initialWindow
    }
  }
  const chunks = []
  if (splitIdx > 0) {
    const rem = splitIdx % CHUNK_SIZE
    let pos = 0
    if (rem > 0) {
      chunks.push(rows.slice(0, rem))
      pos = rem
    }
    while (pos < splitIdx) {
      chunks.push(rows.slice(pos, pos + CHUNK_SIZE))
      pos += CHUNK_SIZE
    }
  }
  const numChunks = chunks.length
  const revealed = active.done ? numChunks : Math.min(active.revealed, numChunks)
  const hasHidden = !active.done && revealed < numChunks
  const tailRows = splitIdx > 0 ? rows.slice(splitIdx) : rows
  const tailKeyRef = useRef(null)
  tailKeyRef.current = active.tailKey ?? (splitIdx > 0 ? rows[splitIdx].key : null)
  const numChunksRef = useRef(numChunks)
  numChunksRef.current = numChunks
  useEffect(() => {
    if (!loaded) return
    if (!hasHidden) {
      if (!active.done) setBackfill({ key: winKey, tailKey: tailKeyRef.current, revealed: numChunksRef.current, done: true })
      return
    }
    const raf = requestAnimationFrame(() => {
      scroller.current?.holdPosition()
      setBackfill((prev) => {
        const cur = prev.key === winKey ? prev : { key: winKey, tailKey: tailKeyRef.current, revealed: 0, done: false }
        const nextRev = cur.revealed + 1
        const total = numChunksRef.current
        return {
          key: winKey,
          tailKey: cur.tailKey ?? tailKeyRef.current,
          revealed: nextRev,
          done: nextRev >= total,
        }
      })
    })
    return () => cancelAnimationFrame(raf)
  }, [loaded, hasHidden, revealed, active.done, winKey])
  // The jump control names what is below it (14.7): queued messages wait above the composer.
  const queuedCount = runs.filter((r) => r.status === 'queued').length

  // Rows present at the first paint, and for two frames after initial backfill
  // completes, do not animate (14.2: nothing animates two frames after a navigation).
  const seen = useRef(new Set())
  const ready = useRef(false)
  useEffect(() => {
    ready.current = false
    if (!loaded || hasHidden) return
    let a = requestAnimationFrame(() => {
      a = requestAnimationFrame(() => {
        ready.current = true
      })
    })
    return () => cancelAnimationFrame(a)
  }, [loaded, hasHidden, winKey])

  const rowsRef = useRef(rows)
  rowsRef.current = rows
  const goTo = useRef(null)
  const toggle = useCallback((key) => {
    setOpen((prev) => {
      const next = new Set(prev)
      if (!next.delete(key)) next.add(key)
      return next
    })
  }, [])
  const ctx = useMemo(
    () => ({
      store,
      threadId,
      toggle,
      isFresh: (id) => {
        if (seen.current.has(id)) return false
        seen.current.add(id)
        return ready.current
      },
      loadItem,
      requestsUi,
      approval: caps?.approval ?? null,
      // Files (not images) are off in this release: no link to one (limits.files).
      filesOn: caps?.limits?.files === true,
      session,
      // A quoted message, when it is on the page: brought into view and shown.
      goTo: (goTo.current = (id, again = false) => {
        const find = () => contentEl.current?.querySelector(`.chat-row[data-item-id="${CSS.escape(id)}"]`)
        const row = find()
        if (!row) {
          // Folded away in its finished turn: the turn's folds open first.
          const entry = again ? null : store.selectEntry(threadId, id)
          if (!entry?.runId) return
          setOpen((prev) => new Set([...prev, ...foldKeysOf(rowsRef.current, entry.runId)]))
          requestAnimationFrame(() => requestAnimationFrame(() => goTo.current(id, true)))
          return
        }
        row.scrollIntoView({ block: 'center', behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' })
        delete row.dataset.flash
        requestAnimationFrame(() => (row.dataset.flash = ''))
        setTimeout(() => delete row.dataset.flash, 1500)
      }),
      // Keep planning and Deny take what the person typed as feedback.
      takeDraft: drafts ? () => drafts.take(threadId) : null,
      // A message that was not sent goes back into the composer, in front of
      // anything typed since, and the composer takes focus.
      putBack: drafts
        ? (text, from) => {
            drafts.restore(threadId, text)
            from?.closest?.('.chat-host')?.querySelector('.chat-input')?.focus()
          }
        : null,
    }),
    [store, threadId, toggle, loadItem, requestsUi, drafts, caps?.approval, caps?.limits?.files, session],
  )

  const scrollEl = useRef(null)
  const contentEl = useRef(null)
  const spacerEl = useRef(null)
  const scroller = useRef(null)
  const [jump, setJump] = useState(false)
  useLayoutEffect(() => {
    scroller.current = createScroller({ el: scrollEl.current, content: contentEl.current, spacer: spacerEl.current, onJump: setJump })
    return () => scroller.current.dispose()
  }, [])

  // A new turn of the person's own goes 24 px from the top (only while following).
  const lastTurn = useRef(undefined)
  useLayoutEffect(() => {
    let id = null
    for (let i = entries.length - 1; i >= 0; i--) {
      if (isHumanTurn(entries[i])) {
        id = entries[i].id
        break
      }
    }
    const before = lastTurn.current
    lastTurn.current = id
    if (before !== undefined && loaded && ready.current && id && id !== before) {
      scroller.current?.placeTurn(contentEl.current.querySelector(`[data-row-key="${CSS.escape(id)}"]`))
    } else scroller.current?.settle()
    if (!loaded) lastTurn.current = undefined
  }, [rows, revealed, loaded])

  // A message just sent goes 24 px from the top at once, before the hub answers.
  const lastPending = useRef(null)
  useLayoutEffect(() => {
    const newest = pending.length ? pending[pending.length - 1].clientId : null
    if (newest && newest !== lastPending.current && pending[pending.length - 1].status === 'sending') {
      scroller.current?.placeTurn(contentEl.current.querySelector(`[data-row-key="${CSS.escape(`p:${newest}`)}"]`))
    } else scroller.current?.settle()
    lastPending.current = newest
  }, [pending])

  const isEmpty = !closed && loaded && !rows.length && !pending.length

  return (
    <TimelineCtx.Provider value={ctx}>
      <div class="chat-scroll-wrap">
        <div class="chat-scroll" ref={scrollEl} tabIndex={-1} data-type-to-composer="">
          <div class="chat-column" ref={contentEl} data-empty={isEmpty ? 'true' : 'false'}>
            {loading ? (
              <div class="chat-transient" role="status">
                {loading}
              </div>
            ) : null}
            {!hasHidden ? (
              <EarlierTurns store={store} threadId={threadId} cursor={cursor} gen={gen} loadHistory={loadHistory} scroller={scroller} scrollEl={scrollEl} />
            ) : null}
            {closed ? (
              <p class="chat-closed" role="status">
                {CLOSED_WORDS[closed]}
              </p>
            ) : isEmpty ? (
              <div class="chat-empty-wrap">
                <p class="chat-empty">What should we work on?</p>
                {phoneSubtitle(threadMachineName(thread), thread?.cwd) ? (
                  <p class="chat-empty-meta">{phoneSubtitle(threadMachineName(thread), thread?.cwd)}</p>
                ) : null}
              </div>
            ) : null}
            <ol class="chat-timeline">
              {chunks.map((chunk, i) => {
                const distFromTail = numChunks - 1 - i
                return distFromTail < revealed ? <MemoChunk key={`b:${distFromTail}`} rows={chunk} ctx={ctx} /> : null
              })}
              <MemoChunk key="tail" rows={tailRows} ctx={ctx} />
              {loaded && !closed && <HumanChecks store={store} threadId={threadId} />}
              {closed ? null : <SwitchPending thread={thread} />}
              {/* A sent entry stays until its committed item replaces it, so it never blinks. */}
              {closed
                ? null
                : pending.map((p) => <PendingRow key={`p:${p.clientId}`} entry={p} outbox={outbox} closed={closed !== null} canDecide={canDecide} />)}
            </ol>
          </div>
          <div class="chat-spacer" ref={spacerEl} aria-hidden="true" />
        </div>
        {outbox && !closed ? (
          <ReplyGestures
            el={contentEl}
            entryOf={(id) => store.selectEntry(threadId, id)}
            fileUrl={attachmentUrl}
            onReply={(quote) => {
              replies.set(threadId, quote)
              // Within the gesture, so a phone's keyboard comes up.
              scrollEl.current?.closest('.chat')?.querySelector('.chat-input')?.focus()
            }}
          />
        ) : null}
        {jump ? (
          <button
            type="button"
            class="chat-jump"
            onPointerDown={(e) => e.preventDefault()}
            onClick={() => scroller.current?.scrollToEnd()}
          >
            {queuedCount ? `Scroll to end · ${queuedCount} queued` : 'Scroll to end'}
          </button>
        ) : null}
      </div>
    </TimelineCtx.Provider>
  )
}
