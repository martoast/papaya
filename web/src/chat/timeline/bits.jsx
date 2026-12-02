// Small pieces the rows share: elapsed time on the shared tick, a body that
// may have been left out of the snapshot, a fold toggle.

import { useContext, useEffect, useRef, useState } from 'preact/hooks'
import { sharedTicker, formatElapsed, TABULAR_CLASS } from '../helpers/tick.js'
import { createDelayedStatus } from '../helpers/delayedStatus.js'
import { TimelineCtx } from './context.js'
import { markVisibleAnimation } from '../helpers/visibleAnimation.js'

/** "42 s", rewritten once a second without re-rendering (14.3). */
export function Elapsed({ since, format = formatElapsed }) {
  const el = useRef(null)
  useEffect(() => sharedTicker().register(el.current, since, format), [since, format])
  return <span ref={el} class={TABULAR_CLASS} />
}

/** A transient status shown only after 400 ms and kept 400 ms. */
export function useDelayed(status) {
  const [shown, setShown] = useState(null)
  const delayed = useRef(null)
  useEffect(() => {
    delayed.current = createDelayedStatus({ onChange: setShown })
    return () => delayed.current.dispose()
  }, [])
  useEffect(() => {
    delayed.current.set(status)
  }, [status])
  return shown
}

/**
 * Renders children(entry) once the full item is at hand: at once when the
 * snapshot carried the body, else fetched when this mounts (rows open on
 * demand, so mounting means opened). A failure says so where the content
 * would be, and a click retries (14.8).
 */
export function WithBody({ entry, children }) {
  const ctx = useContext(TimelineCtx)
  const [state, setState] = useState(entry.bodyOmitted ? { phase: 'loading' } : { phase: 'ready', item: entry })
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    if (!entry.bodyOmitted) {
      setState({ phase: 'ready', item: entry })
      return
    }
    if (!ctx.loadItem) {
      setState({ phase: 'failed' })
      return
    }
    let live = true
    setState({ phase: 'loading' })
    const gen = ctx.store.selectThreadState(ctx.threadId)?.gen
    // A body that arrives after the thread was closed or replaced is dropped.
    const current = () => live && ctx.store.selectThreadState(ctx.threadId)?.gen === gen
    ctx.loadItem(entry.id).then(
      (item) => current() && setState({ phase: 'ready', item: { ...entry, ...item, bodyOmitted: false } }),
      () => current() && setState({ phase: 'failed' }),
    )
    return () => {
      live = false
    }
  }, [entry, attempt])
  const loading = useDelayed(state.phase === 'loading' ? 'Loading…' : null)
  // The slot reserves the same height whatever its phase, and "Loading…" is
  // an overlay inside it: the status appearing or going never moves anything (14.3).
  return (
    <div class="chat-body-slot" data-phase={state.phase}>
      {state.phase === 'ready' ? children(state.item) : null}
      {state.phase === 'failed' ? (
        <button type="button" class="chat-retry" onClick={() => setAttempt((n) => n + 1)}>
          Couldn't load. Click to retry.
        </button>
      ) : null}
      {state.phase === 'loading' && loading ? (
        <div class="chat-loading" role="status">
          {loading}
        </div>
      ) : null}
    </div>
  )
}

/** The button that opens and closes a fold, group or detail. */
export function Toggle({ open, onToggle, children, class: cls = '', label }) {
  return (
    <button type="button" class={`chat-toggle ${cls}`} aria-expanded={open ? 'true' : 'false'} aria-label={label} onClick={onToggle}>
      <span class="chat-chevron" aria-hidden="true" data-open={open ? 'true' : undefined}>
        ›
      </span>
      {children}
    </button>
  )
}

/** A stepped spinner that runs only while on screen and the tab is visible. */
export function Spinner() {
  const el = useRef(null)
  useEffect(() => markVisibleAnimation(el.current), [])
  return <span ref={el} class="chat-spinner" aria-hidden="true" />
}
