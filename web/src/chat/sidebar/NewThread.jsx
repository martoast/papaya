// Starting a chat (04 4.1, owner's ruling): pick the machine and go. A list
// of the machines a chat can start on, the last one used first; the ones
// that cannot are last, disabled, with a short reason. One tap starts the
// chat at the home folder with the default model in Auto; the model, the
// permissions and the name are changed in the chat itself. The hub's refusal
// is one line under the list. Phone first (14.10): rows of at least 44 px,
// nothing to type. Esc or Close goes back, and focus returns to what opened
// it (14.6). Used in a chat window (the sidebar's New) and on its own from
// the + menu (live.js, a sheet with a grabber on small screens).

import { useEffect, useReducer, useRef, useState } from 'preact/hooks'
import { createThread, lastMachine, machineChoices, rememberMachine, requestBody } from './newThread.js'

export const fetchHosts = async () => {
  const res = await fetch('/api/hosts', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
  if (!res.ok) throw new Error(String(res.status))
  return res.json()
}

function useShellMachines(store) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => store.subscribeShell(bump), [store])
  return store.selectShell().machines ?? []
}

function useSocketOpen(socket) {
  const [open, setOpen] = useState(() => !socket || socket.state === 'open')
  useEffect(() => socket?.watchState?.((st) => setOpen(st === 'open')), [socket])
  return open
}

function useHosts(loadHosts) {
  const [hosts, setHosts] = useState(null)
  const [done, setDone] = useState(false)
  useEffect(() => {
    let live = true
    loadHosts()
      .then((h) => live && setHosts(Array.isArray(h) ? h : null))
      .catch(() => {})
      .finally(() => live && setDone(true))
    return () => {
      live = false
    }
  }, [])
  return { hosts, done }
}

/**
 * Starts a chat on machine. Resolves with {thread, body} or rejects with
 * {status, message, words} (newThread.js createThread).
 */
export async function startOn(machine, { create = createThread, storage = globalThis.localStorage } = {}) {
  const body = requestBody(machine)
  const thread = await create(body)
  rememberMachine(machine, storage)
  return { thread, body }
}

/**
 * @param {{store: object, socket?: object, onClose: () => void, onCreated?: (thread: object, body: object) => void,
 *   create?: (body: object) => Promise<object>, loadHosts?: () => Promise<object[]>, storage?: Storage,
 *   refusal?: string}} props  refusal: one already said (a start that was tried before the list showed)
 */
export function NewThread({ store, socket = null, onClose, onCreated = () => {}, create = createThread, loadHosts = fetchHosts, storage = globalThis.localStorage, refusal: initialRefusal = '' }) {
  const shell = useShellMachines(store)
  const { hosts, done } = useHosts(loadHosts)
  const connected = useSocketOpen(socket)
  const choices = done ? machineChoices(shell, hosts, lastMachine(storage)) : []
  const [busy, setBusy] = useState('')
  const [refusal, setRefusal] = useState(initialRefusal)

  const heading = useRef(null)
  const list = useRef(null)
  // Focus: the first machine once the list is there (Enter starts it), else the heading.
  const focused = useRef(false)
  useEffect(() => {
    if (focused.current) return
    const first = list.current?.querySelector('button:not([disabled])')
    if (first) {
      focused.current = true
      first.focus({ preventScroll: true })
    } else heading.current?.focus({ preventScroll: true })
  }, [choices.length])

  const onKey = (e) => {
    if (e.key === 'Escape' && !e.repeat) {
      e.preventDefault()
      e.stopPropagation()
      onClose()
    }
  }
  const go = async (machine) => {
    if (busy) return
    setBusy(machine)
    setRefusal('')
    try {
      const { thread, body } = await startOn(machine, { create, storage })
      onCreated(thread, body)
    } catch (err) {
      setRefusal(err?.words || 'The chat could not be started.')
      setBusy('')
    }
  }

  return (
    <section class="chat-new" aria-labelledby="chat-new-title" onKeyDown={onKey}>
      <div class="chat-new-head">
        <h2 id="chat-new-title" class="chat-new-title" tabIndex={-1} ref={heading}>
          Chat on which machine?
        </h2>
        <button type="button" class="chat-btn" onClick={onClose}>
          Close
        </button>
      </div>
      {!choices.length ? (
        <p class="chat-muted" role="status">
          {!connected && !shell.length ? 'Not connected to Papaya yet. The machines appear when it connects.' : 'Loading machines…'}
        </p>
      ) : null}
      <ul class="chat-new-machines" ref={list} aria-labelledby="chat-new-title">
        {choices.map((m) => (
          <li key={m.name}>
            <button type="button" class="chat-new-machine" disabled={!!m.reason || (busy && busy !== m.name)} aria-busy={busy === m.name ? 'true' : undefined} onClick={() => go(m.name)}>
              <span class="chat-new-name">{m.name}</span>
              <span class="chat-meta">{busy === m.name ? 'Starting…' : m.reason}</span>
            </button>
          </li>
        ))}
      </ul>
      {refusal ? (
        <p class="chat-new-refusal" role="alert">
          {refusal}
        </p>
      ) : null}
    </section>
  )
}
