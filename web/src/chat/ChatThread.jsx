// The minimal chat view (package U1): the thread header and the timeline as a
// plain list, one row per item, streaming overlays merged in. It exists to
// prove the socket, store and mount path end to end; Markdown, folding and the
// composer come in U2 to U4.
//
// Components take ids and read from the store. A row subscribes to its own
// entry and re-renders only when that entry's object changes; no handler kept
// in a long-lived place closes over a thread's item list. Every piece of
// thread content is rendered as a text node.

import { Component } from 'preact'
import { useEffect, useReducer, useRef, useState } from 'preact/hooks'
import { typeLabel, rowText, showsFullText, threadTitle, statusLabel } from './rowText.js'
import { createDelayedStatus } from './helpers/delayedStatus.js'
import { markVisibleAnimation } from './helpers/visibleAnimation.js'

const selectThread = (store, threadId) => store.selectThread(threadId)
const selectIds = (store, threadId) => store.selectTimelineIds(threadId)
const selectLoaded = (store, threadId) => store.selectThreadState(threadId) !== null

// Reads one value from the store and re-renders only when it changes
// (selectors return the same reference while nothing changed).
function useThreadValue(store, threadId, select) {
  const [, rerender] = useReducer((n) => n + 1, 0)
  const value = select(store, threadId)
  const last = useRef(value)
  last.current = value
  useEffect(() => {
    const check = () => {
      if (select(store, threadId) !== last.current) rerender()
    }
    const off = store.subscribe(threadId, check)
    check() // a change between render and subscribe
    return off
  }, [store, threadId, select])
  return value
}

// A transient status shown only after 400 ms and kept 400 ms (14.3).
function useDelayed(status) {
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

function Header({ store, threadId }) {
  const thread = useThreadValue(store, threadId, selectThread)
  const dot = useRef(null)
  useEffect(() => markVisibleAnimation(dot.current), [])
  return (
    <header class="chat-header">
      <h2 class="chat-title">{threadTitle(thread)}</h2>
      {thread?.machine ? <span class="chat-machine">{thread.machine}</span> : null}
      <span class="chat-status" data-status={thread?.status ?? 'loading'} data-offline={thread?.offline ? 'true' : undefined}>
        <span class="chat-status-dot" ref={dot} aria-hidden="true" />
        <span class="chat-status-text">{statusLabel(thread)}</span>
      </span>
    </header>
  )
}

class ItemRow extends Component {
  constructor(props) {
    super(props)
    this.state = { entry: props.store.selectEntry(props.threadId, props.itemId) }
    this.update = () => {
      const entry = this.props.store.selectEntry(this.props.threadId, this.props.itemId)
      if (entry && entry !== this.state.entry) this.setState({ entry })
    }
  }

  componentDidMount() {
    this.off = this.props.store.subscribe(this.props.threadId, this.update)
    this.update()
  }

  componentWillUnmount() {
    this.off()
  }

  shouldComponentUpdate(props, state) {
    return state.entry !== this.state.entry || props.itemId !== this.props.itemId
  }

  render() {
    const { entry } = this.state
    if (!entry) return null
    return (
      <li
        class="chat-row"
        data-type={entry.type}
        data-status={entry.status}
        data-streaming={entry.streaming ? 'true' : undefined}
      >
        <div class="chat-row-meta">
          <span class="chat-row-type">{typeLabel(entry)}</span>
          <span class="chat-row-status">{entry.status}</span>
        </div>
        <p class={showsFullText(entry) ? 'chat-row-text chat-row-text-full' : 'chat-row-text'}>{rowText(entry)}</p>
      </li>
    )
  }
}

function Timeline({ store, threadId }) {
  const ids = useThreadValue(store, threadId, selectIds)
  const loaded = useThreadValue(store, threadId, selectLoaded)
  const loading = useDelayed(loaded ? null : 'Loading…')
  return (
    <div class="chat-scroll" tabIndex={-1} data-type-to-composer="">
      <div class="chat-column">
        {loading ? (
          <div class="chat-transient" role="status">
            {loading}
          </div>
        ) : null}
        {loaded && !ids.length ? <p class="chat-empty">What should we work on?</p> : null}
        <ol class="chat-timeline">
          {ids.map((id) => (
            <ItemRow key={id} store={store} threadId={threadId} itemId={id} />
          ))}
        </ol>
      </div>
    </div>
  )
}

/**
 * One chat thread: header and timeline, read from the store by id.
 * @param {{store: ReturnType<import('./store.js').createStore>, threadId: string}} props
 */
export function ChatThread({ store, threadId }) {
  return (
    <section class="chat" data-thread-id={threadId}>
      <Header store={store} threadId={threadId} />
      <Timeline store={store} threadId={threadId} />
    </section>
  )
}
