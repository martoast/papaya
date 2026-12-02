// The sidebar (package U6, 04 4.1, 14.5): agents first, then tasks by
// machine; one status per row in words and colour; rows that are working or
// already read recede, rows that need the person never do; unread results;
// offline machines. Rows are buttons in the page (keyboard, screen readers);
// pressing one starts loading its thread before the click completes.

import { useEffect, useReducer, useRef } from 'preact/hooks'
import { buildSidebar } from './model.js'
import { useDelayed } from '../timeline/bits.jsx'
import { markVisibleAnimation } from '../helpers/visibleAnimation.js'

function useShell(store) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => store.subscribeShell(bump), [store])
  return store.selectShell()
}

function useUnread(unread) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => unread.subscribe(bump), [unread])
  return unread
}

function StatusIcon({ status }) {
  const el = useRef(null)
  useEffect(() => (status === 'working' ? markVisibleAnimation(el.current) : undefined), [status])
  return <span ref={el} class="chat-side-icon" data-status={status} aria-hidden="true" />
}

// A row shows its label in words when it needs the person or carries news;
// otherwise the words are for screen readers only.
const LOUD = new Set(['approval', 'answer', 'failed', 'limited', 'unread'])

function Row({ row, current, onOpen, onPrefetch }) {
  return (
    <li>
      <button
        type="button"
        class="chat-side-row"
        data-status={row.status}
        data-recede={row.recede && !current ? 'true' : undefined}
        data-offline={row.offline ? 'true' : undefined}
        aria-current={current ? 'true' : undefined}
        onPointerDown={() => onPrefetch(row.id)}
        onClick={() => onOpen(row.id)}
      >
        <StatusIcon status={row.status} />
        <span class="chat-side-text">
          <span class="chat-side-name">
            {row.name || row.title}
            {row.name ? <span class="chat-side-machine"> · {row.machine}</span> : null}
          </span>
          {row.lastLine ? <span class="chat-side-last">{row.lastLine}</span> : null}
        </span>
        <span class={LOUD.has(row.status) ? 'chat-side-label' : 'chat-sr'}>
          {row.label}
          {row.offline ? ' · offline' : ''}
        </span>
      </button>
    </li>
  )
}

/**
 * @param {{store: object, unread: object, current: string|null, onOpen: (id: string) => void,
 *   onPrefetch: (id: string) => void, onNew: () => void, newRef?: object,
 *   showSettled: boolean, onToggleSettled: () => void}} props
 */
export function Sidebar({ store, unread, current, onOpen, onPrefetch, onNew, newRef, showSettled, onToggleSettled }) {
  const shell = useShell(store)
  useUnread(unread)
  useEffect(() => {
    if (shell.seq !== null) unread.adopt(shell.threads)
  }, [shell])
  const loading = useDelayed(shell.seq === null ? 'Loading…' : null)
  const model = buildSidebar(shell, { showSettled, isUnread: (t) => unread.isUnread(t) })
  const rows = (list) => (
    <ul class="chat-side-list">
      {list.map((r) => (
        <Row key={r.id} row={r} current={r.id === current} onOpen={onOpen} onPrefetch={onPrefetch} />
      ))}
    </ul>
  )
  return (
    <nav class="chat-side" aria-label="Threads">
      <div class="chat-side-head">
        <h2 class="chat-side-title">Chats</h2>
        <button type="button" class="chat-btn" ref={newRef} onClick={onNew}>
          New
        </button>
      </div>
      {loading ? <p class="chat-side-note">{loading}</p> : null}
      {model.agents.length ? (
        <section aria-label="Agents">
          <h3 class="chat-side-section">Agents</h3>
          {rows(model.agents)}
        </section>
      ) : null}
      {model.groups.length || model.settledCount ? (
        <section aria-label="Tasks">
          <h3 class="chat-side-section">Tasks</h3>
          {model.groups.map((g) => (
            <div key={g.machine} class="chat-side-group" data-offline={g.online ? undefined : 'true'}>
              <h4 class="chat-side-machine-head">
                {g.machine}
                {g.online ? '' : ' · offline'}
              </h4>
              {rows(g.rows)}
            </div>
          ))}
          {model.settledCount ? (
            <button type="button" class="chat-link chat-side-settled" aria-expanded={showSettled ? 'true' : 'false'} onClick={onToggleSettled}>
              {showSettled ? 'Hide settled' : `Show settled (${model.settledCount})`}
            </button>
          ) : null}
        </section>
      ) : null}
    </nav>
  )
}
