// The Conductor's activity (activity.js): in the Conductor's chat, in place
// of the conversation, a compact list of what Papaya's watcher noticed and
// what the Conductor did, newest first. A line about a chat opens it. New
// lines come in live (ACTIVITY_EVENT); older ones a page at a time.

import { useEffect, useRef, useState } from 'preact/hooks'
import { ACTIVITY_EVENT, activityKind, activityTime, createActivityApi, mergeEntries, oldestId } from './activity.js'

const ICON = {
  noticed: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <path d="M1.5 8s2.5-4.5 6.5-4.5S14.5 8 14.5 8 12 12.5 8 12.5 1.5 8 1.5 8z" />
      <circle cx="8" cy="8" r="2" />
    </svg>
  ),
  acted: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M2.5 8.5l3.5 3.5 7.5-8" />
    </svg>
  ),
  pinged: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M4 11V7a4 4 0 0 1 8 0v4l1.5 1.5h-11z" />
      <path d="M6.5 14h3" />
    </svg>
  ),
}

/**
 * @param {{openThread?: ((id: string) => void)|null, api?: ReturnType<typeof createActivityApi>, win?: Window}} props
 */
export function ActivityView({ openThread = null, api = null, win = globalThis }) {
  const hub = useRef(api ?? createActivityApi()).current
  const [entries, setEntries] = useState([])
  const [more, setMore] = useState(false)
  const [state, setState] = useState('loading') // loading | ready | error
  const [error, setError] = useState('')
  const [older, setOlder] = useState(false)
  const alive = useRef(true)
  const first = useRef(true)
  useEffect(() => () => (alive.current = false), [])

  // The newest page; again on every new line, merged with what is shown.
  // Only the first says whether there are older lines: later ones overlap.
  const loadNewest = () =>
    hub
      .page()
      .then((p) => {
        if (!alive.current) return
        setEntries((cur) => mergeEntries(cur, p.entries))
        if (first.current) setMore(p.more)
        first.current = false
        setState('ready')
      })
      .catch((err) => {
        if (!alive.current) return
        setError(err?.message || 'Could not load the activity.')
        setState((s) => (s === 'loading' ? 'error' : s))
      })
  useEffect(() => {
    loadNewest()
    const onNew = () => loadNewest()
    win.addEventListener?.(ACTIVITY_EVENT, onNew)
    return () => win.removeEventListener?.(ACTIVITY_EVENT, onNew)
  }, [])

  const loadOlder = () => {
    if (older) return
    setOlder(true)
    hub
      .page({ before: oldestId(entries) })
      .then((p) => {
        if (!alive.current) return
        setEntries((cur) => mergeEntries(cur, p.entries))
        setMore(p.more)
      })
      .catch((err) => alive.current && setError(err?.message || 'Could not load the activity.'))
      .finally(() => alive.current && setOlder(false))
  }

  const now = Date.now()
  return (
    <div class="chat-activity" role="region" aria-label="Conductor activity">
      {state === 'loading' ? <p class="chat-activity-empty">Loading…</p> : null}
      {state === 'error' ? (
        <p class="chat-activity-empty" role="alert">
          {error}
        </p>
      ) : null}
      {state === 'ready' && entries.length === 0 ? (
        <p class="chat-activity-empty">Nothing yet. What Papaya’s watcher notices and what the Conductor does will show here.</p>
      ) : null}
      {entries.length > 0 ? (
        <ul class="chat-activity-list">
          {entries.map((e) => {
            const k = activityKind(e.kind)
            return (
              <li key={e.id} class="chat-activity-row" data-kind={k.tone}>
                <time class="chat-activity-time" dateTime={new Date(e.at).toISOString()} title={new Date(e.at).toLocaleString()}>
                  {activityTime(e.at, now)}
                </time>
                <span class="chat-activity-kind">
                  {ICON[k.tone] ?? null}
                  <span>{k.word}</span>
                </span>
                <span class="chat-activity-body">
                  {e.chatName && e.chatId && openThread ? (
                    <button type="button" class="chat-activity-chat" onClick={() => openThread(e.chatId)} title={`Open ${e.chatName}`}>
                      {e.chatName}
                    </button>
                  ) : e.chatName ? (
                    <span class="chat-activity-chat" data-plain="true">
                      {e.chatName}
                    </span>
                  ) : null}
                  <span class="chat-activity-text">{e.text}</span>
                </span>
              </li>
            )
          })}
        </ul>
      ) : null}
      {more && state === 'ready' ? (
        <button type="button" class="chat-bg-stop chat-activity-more" onClick={loadOlder} disabled={older}>
          {older ? 'Loading…' : 'Older'}
        </button>
      ) : null}
    </div>
  )
}
