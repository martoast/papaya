// The new-thread screen (04 4.1): a machine from the shell, the folder the
// agent works in, an optional name, the model and the permission mode. It
// creates the thread (POST /api/threads) and says each refusal in words on the
// form. Esc or Close goes back, and focus returns to what opened it (14.6).
// Used inside a chat window (the sidebar's New) and on its own from the page's
// + menu (../live.js).

import { useEffect, useReducer, useRef, useState } from 'preact/hooks'
import { MODES, DEFAULT_MODE, DEFAULT_MODEL, checkForm, createThread, firstMachine, lastFolder, rememberFolder, requestBody } from './newThread.js'

const ago = (ms) => {
  const m = Math.round((Date.now() - ms) / 60000)
  if (m < 60) return `${m} min ago`
  const h = Math.round(m / 60)
  return h < 48 ? `${h} h ago` : `${Math.round(h / 24)} days ago`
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

function useCaps(socket) {
  const [caps, setCaps] = useState(() => socket?.capabilities?.() ?? {})
  useEffect(() => socket?.watchCapabilities?.(setCaps), [socket])
  return caps
}

/**
 * @param {{store: object, socket?: object, onClose: () => void, onCreated?: (thread: object, body: object) => void,
 *   create?: (body: object) => Promise<object>, storage?: Storage}} props
 */
export function NewThread({ store, socket = null, onClose, onCreated = () => {}, create = createThread, storage = globalThis.localStorage }) {
  const machines = useShellMachines(store)
  const caps = useCaps(socket)
  const connected = useSocketOpen(socket)
  const models = Array.isArray(caps.models) && caps.models.length ? caps.models : [DEFAULT_MODEL]
  const modes = caps.planMode ? [...MODES, { id: 'plan', label: 'Plan' }] : MODES

  const [form, setForm] = useState(() => ({ machine: '', cwd: '', name: '', model: DEFAULT_MODEL, permMode: DEFAULT_MODE }))
  const [problems, setProblems] = useState({})
  const [refusal, setRefusal] = useState('')
  const [busy, setBusy] = useState(false)
  const touchedCwd = useRef(false)

  // The first online machine, once the shell has arrived; its last folder.
  useEffect(() => {
    if (form.machine || !machines.length) return
    const m = firstMachine(machines)
    if (m) setForm((f) => ({ ...f, machine: m, cwd: touchedCwd.current ? f.cwd : lastFolder(m, storage) }))
  }, [machines])

  const heading = useRef(null)
  useEffect(() => heading.current?.focus({ preventScroll: true }), [])
  const onKey = (e) => {
    if (e.key === 'Escape' && !e.repeat) {
      e.preventDefault()
      e.stopPropagation()
      onClose()
    }
  }
  const set = (field) => (e) => {
    const value = e.currentTarget.value
    if (field === 'cwd') touchedCwd.current = true
    setForm((f) => {
      const next = { ...f, [field]: value }
      // Another machine: its own last folder, unless one was typed.
      if (field === 'machine' && !touchedCwd.current) next.cwd = lastFolder(value, storage)
      return next
    })
    setProblems((p) => ({ ...p, [field]: undefined }))
    setRefusal('')
  }

  const submit = async (e) => {
    e.preventDefault()
    if (busy) return
    const found = checkForm(form, machines)
    setProblems(found)
    const first = Object.keys(found)[0]
    if (first) {
      e.currentTarget.querySelector(`[name="${first}"]`)?.focus()
      return
    }
    setBusy(true)
    setRefusal('')
    try {
      const body = requestBody(form)
      const thread = await create(body)
      rememberFolder(body.machine, body.cwd, storage)
      onCreated(thread, body)
    } catch (err) {
      setRefusal(err?.words || 'The thread could not be created.')
    } finally {
      setBusy(false)
    }
  }

  const fieldError = (id) => (problems[id] ? <p class="chat-new-error" id={`chat-new-${id}-error`}>{problems[id]}</p> : null)
  const described = (id) => (problems[id] ? `chat-new-${id}-error` : undefined)

  return (
    <section class="chat-new" aria-labelledby="chat-new-title" onKeyDown={onKey}>
      <div class="chat-new-head">
        <h2 id="chat-new-title" class="chat-new-title" tabIndex={-1} ref={heading}>
          Chat with an agent
        </h2>
        <button type="button" class="chat-btn" onClick={onClose}>
          Close
        </button>
      </div>
      {!connected && !machines.length ? (
        <p class="chat-new-refusal" role="status">
          Not connected to Papaya yet. The machines appear when it connects.
        </p>
      ) : null}
      <form class="chat-new-form" onSubmit={submit} noValidate>
        <label class="chat-new-field">
          <span class="chat-new-label">Machine</span>
          <select name="machine" value={form.machine} onChange={set('machine')} aria-invalid={problems.machine ? 'true' : undefined} aria-describedby={described('machine')}>
            {!form.machine ? <option value="">{machines.length ? 'Choose a machine' : connected ? 'Loading machines…' : 'Not connected'}</option> : null}
            {machines.map((m) => (
              <option key={m.name} value={m.name} disabled={!m.online}>
                {m.online ? m.name : `${m.name} (offline${m.lastSeen ? `, seen ${ago(m.lastSeen)}` : ''})`}
              </option>
            ))}
          </select>
          {fieldError('machine')}
        </label>
        <label class="chat-new-field">
          <span class="chat-new-label">Folder</span>
          <input
            name="cwd"
            type="text"
            value={form.cwd}
            onInput={set('cwd')}
            placeholder="/home/you/project"
            autocomplete="off"
            spellcheck={false}
            required
            aria-invalid={problems.cwd ? 'true' : undefined}
            aria-describedby={described('cwd')}
          />
          {fieldError('cwd')}
        </label>
        <label class="chat-new-field">
          <span class="chat-new-label">
            Name <span class="chat-muted">(optional)</span>
          </span>
          <input name="name" type="text" value={form.name} onInput={set('name')} maxLength={64} autocomplete="off" aria-invalid={problems.name ? 'true' : undefined} aria-describedby={described('name')} />
          {fieldError('name')}
        </label>
        <div class="chat-new-row">
          <label class="chat-new-field">
            <span class="chat-new-label">Model</span>
            <select name="model" value={form.model} onChange={set('model')}>
              {models.map((m) => (
                <option key={m} value={m}>
                  {m === 'default' ? 'Default' : m}
                </option>
              ))}
            </select>
          </label>
          <label class="chat-new-field">
            <span class="chat-new-label">Permissions</span>
            <select name="permMode" value={form.permMode} onChange={set('permMode')}>
              {modes.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.label}
                </option>
              ))}
            </select>
          </label>
        </div>
        {refusal ? (
          <p class="chat-new-refusal" role="alert">
            {refusal}
          </p>
        ) : null}
        <div class="chat-new-actions">
          <button type="submit" class="chat-btn chat-btn-primary" aria-busy={busy ? 'true' : undefined}>
            {busy ? 'Starting…' : 'Start'}
          </button>
        </div>
      </form>
    </section>
  )
}
