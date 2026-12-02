// The new-thread screen, a stub for now (U6): the machines from the shell
// with what is installed on each. Starting a thread needs the hub's thread
// routes; until then it says so. Esc or Close goes back, and focus returns
// to what opened it (14.6).

import { useEffect, useReducer, useRef } from 'preact/hooks'

const ago = (ms) => {
  const m = Math.round((Date.now() - ms) / 60000)
  if (m < 60) return `${m} min ago`
  const h = Math.round(m / 60)
  return h < 48 ? `${h} h ago` : `${Math.round(h / 24)} days ago`
}

export function NewThread({ store, onClose }) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => store.subscribeShell(bump), [store])
  const machines = store.selectShell().machines
  const heading = useRef(null)
  useEffect(() => heading.current?.focus({ preventScroll: true }), [])
  const onKey = (e) => {
    if (e.key === 'Escape' && !e.repeat) {
      e.preventDefault()
      e.stopPropagation()
      onClose()
    }
  }
  return (
    <section class="chat-new" aria-labelledby="chat-new-title" onKeyDown={onKey}>
      <div class="chat-new-head">
        <h2 id="chat-new-title" class="chat-new-title" tabIndex={-1} ref={heading}>
          New thread
        </h2>
        <button type="button" class="chat-btn" onClick={onClose}>
          Close
        </button>
      </div>
      <p class="chat-muted">Choose a machine. Starting a thread from here comes with the hub's thread routes; for now this lists what each machine has.</p>
      <ul class="chat-new-machines">
        {machines.map((m) => (
          <li key={m.name} class="chat-new-machine" data-online={m.online ? 'true' : 'false'}>
            <span class="chat-new-name">{m.name}</span>
            <span class="chat-meta">
              {m.online
                ? Object.entries(m.agents ?? {})
                    .map(([k, v]) => `${k} ${v}`)
                    .join(' · ') || 'online'
                : `offline${m.lastSeen ? ` · seen ${ago(m.lastSeen)}` : ''}`}
            </span>
          </li>
        ))}
      </ul>
    </section>
  )
}
