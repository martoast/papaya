// Settings > Devices: which devices may approve, and enrolling this one
// (the enrolment step of the pilot; docs/chat/progress/henry-b7.md).
//
// - This device's standing: enrolled (with its label), a machine that runs
//   agents (never approves), or not enrolled.
// - Not enrolled: the form. A label, and the one-time code an operator gets
//   with `papaya chat-enrol-code` on the Papaya host. The code's shape (43
//   base64url characters) is checked before it is sent.
// - Enrolled: "Confirm it is you" (POST /api/chat/session), then every chat
//   connection reconnects to read its new hello. Enrolling does not sign in.
// - The list: rename (needs an approving session) and remove, with the
//   hub's refusal in words where it happened.
// - Approvals need HTTPS (the session cookie is Secure): said at the top.
// - Conductor calls: computers that run agents can take a Conductor call
//   only where the person turned calls on here, from an enrolled device
//   with an active session; turning it off ends a call running there.

import { useEffect, useRef, useState } from 'preact/hooks'
import { codeProblem, defaultLabel, needsHttps, HTTPS_WORDS } from './api.js'
import { APPROVALS_PAUSED, APPROVE_ELSEWHERE } from '../requests/ApprovalGate.jsx'

/** How long to wait for a chat connection's new hello after confirming. */
export const CONFIRM_WAIT_MS = 10_000

// What a new hello's approval means, as the result of confirming.
const AFTER_CONFIRM = {
  here: { phase: 'done', words: 'Confirmed: approving from this device is on.' },
  confirm: { phase: 'retry', words: 'Papaya did not get the session: the browser may have refused its cookie. Try again.' },
  paused: { phase: 'refused', words: APPROVALS_PAUSED + '.' },
  other_device: { phase: 'refused', words: `This device still cannot approve. ${APPROVE_ELSEWHERE}.` },
  enrol: { phase: 'refused', words: 'This device is not enrolled any more. Enrol it again.' },
}

const when = (ms) => (ms ? new Date(ms).toLocaleDateString([], { year: 'numeric', month: 'short', day: 'numeric' }) : '')

export function EnrolForm({ api, self, onEnrolled, secure }) {
  const [label, setLabel] = useState(defaultLabel())
  const [code, setCode] = useState('')
  const [touched, setTouched] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const problem = codeProblem(code)
  const submit = async (e) => {
    e.preventDefault()
    setTouched(true)
    // A page that cannot keep the session never sends the one-time code;
    // a code of the wrong shape never leaves the page either: the field says why.
    if (!secure || busy) return
    if (problem) {
      e.currentTarget.querySelector('#dev-code-input')?.focus()
      return
    }
    setBusy(true)
    setError('')
    try {
      await api.enrol(self.nodeId, label.trim() || defaultLabel(), code)
      onEnrolled()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form class="dev-form" onSubmit={submit}>
      <p class="dev-note">
        To enrol this device, run <code>papaya chat-enrol-code</code> on the Papaya host (as the user Papaya runs as) and paste the code here. It
        works once, for 15 minutes, for your login.
      </p>
      <label class="dev-label" for="dev-label-input">
        Name of this device
      </label>
      <input id="dev-label-input" class="lg-field dev-input" value={label} maxlength={80} onInput={(e) => setLabel(e.currentTarget.value)} />
      <label class="dev-label" for="dev-code-input">
        Enrolment code
      </label>
      <input
        id="dev-code-input"
        class="lg-field dev-input dev-code"
        value={code}
        autocomplete="off"
        autocapitalize="off"
        spellcheck={false}
        aria-invalid={touched && problem ? 'true' : undefined}
        aria-describedby="dev-code-help"
        onInput={(e) => setCode(e.currentTarget.value)}
        onBlur={() => setTouched(true)}
      />
      <p id="dev-code-help" class={touched && problem ? 'dev-error' : 'dev-hint'} role={touched && problem ? 'alert' : undefined}>
        {touched && problem ? problem : '43 characters, letters, digits, - and _'}
      </p>
      {error ? (
        <p class="dev-error" role="alert">
          {error}
        </p>
      ) : null}
      {/* Never disabled for the code's shape: a disabled button that has focus drops it. */}
      <button type="submit" class="lg-pill-btn lg-pill-primary dev-btn" disabled={!secure || busy}>
        {busy ? 'Enrolling…' : 'Enrol this device'}
      </button>
    </form>
  )
}

/** "Confirm it is you": a person session for this device. Settings > Accounts offers the same on a refusal that needs one. */
export function ConfirmStep({ api, secure }) {
  const [state, setState] = useState({ phase: 'idle', words: '' })
  const timer = useRef(null)
  const waiting = useRef(null) // the chat's cancel for listeners still waiting for a hello
  const stopWaiting = () => {
    clearTimeout(timer.current)
    waiting.current?.()
    waiting.current = null
  }
  // Closing the panel stops waiting too.
  useEffect(() => stopWaiting, [])
  const confirm = async () => {
    // A page that cannot keep the session never asks for one.
    if (!secure) return
    setState({ phase: 'busy', words: '' })
    try {
      await api.mintSession()
    } catch (err) {
      setState({ phase: err.temporary ? 'retry' : 'refused', words: err.temporary ? `${err.message} Try again.` : err.message })
      return
    }
    // The session request alone proves nothing: the chat reconnects, and its
    // NEW connection's hello says whether approving is on (12 T1).
    setState({ phase: 'busy', words: '' })
    stopWaiting() // a retry never leaves the previous attempt listening
    let answered = false
    let counted = false
    const detail = {
          onCount: (n) => {
            counted = true
            if (n > 0) return
            answered = true
            setState({ phase: 'requested', words: 'Confirmation requested. It is checked when a chat is open: its approval card then says whether approving is on.' })
          },
          onHello: (approval) => {
            if (answered) return
            answered = true
            stopWaiting()
            setState(AFTER_CONFIRM[approval] ?? AFTER_CONFIRM.other_device)
          },
    }
    window.dispatchEvent(new CustomEvent('papaya:chat-session', { detail }))
    waiting.current = detail.cancel ?? null
    // The chat answers during the dispatch when it is loaded; no answer means
    // no chat is open on this page.
    if (!counted && !answered) {
      answered = true
      setState({ phase: 'requested', words: 'Confirmation requested. It is checked when a chat is open: its approval card then says whether approving is on.' })
    }
    if (!answered) {
      timer.current = setTimeout(() => {
        if (answered) return
        answered = true
        stopWaiting() // a timeout leaves no listener behind
        setState({ phase: 'retry', words: 'No chat connection confirmed it in time. Try again.' })
      }, CONFIRM_WAIT_MS)
    }
  }
  return (
    <div class="dev-confirm">
      {state.phase === 'done' || state.phase === 'requested' ? (
        <p class={state.phase === 'done' ? 'dev-ok' : 'dev-note'} role="status">
          {state.words}
        </p>
      ) : (
        <>
          <button type="button" class="lg-pill-btn lg-pill-primary dev-btn" disabled={!secure || state.phase === 'busy' || state.phase === 'refused'} onClick={confirm}>
            {state.phase === 'busy' ? 'Confirming…' : state.phase === 'retry' ? 'Try again' : 'Confirm it is you'}
          </button>
          <span class="dev-hint">to approve from this device</span>
        </>
      )}
      {state.phase === 'retry' || state.phase === 'refused' ? (
        <p class="dev-error" role="alert">
          {state.words}
        </p>
      ) : null}
    </div>
  )
}

export function DeviceRow({ api, device, self, onChanged }) {
  const [mode, setMode] = useState('view') // view | rename | remove
  const [label, setLabel] = useState(device.label)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const mine = device.nodeId === self.nodeId
  const run = async (fn) => {
    setBusy(true)
    setError('')
    try {
      await fn()
      setMode('view')
      onChanged()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <li class="dev-row" data-node={device.nodeId}>
      {mode === 'rename' ? (
        <form
          class="dev-row-edit"
          onSubmit={(e) => {
            e.preventDefault()
            if (label.trim()) run(() => api.relabel(device.nodeId, label.trim()))
          }}
        >
          <input class="lg-field dev-input" aria-label="New name" value={label} maxlength={80} onInput={(e) => setLabel(e.currentTarget.value)} />
          <button type="submit" class="lg-pill-btn lg-pill-primary dev-btn" disabled={busy || !label.trim()}>
            Save
          </button>
          <button type="button" class="lg-pill-btn dev-btn" onClick={() => setMode('view')}>
            Cancel
          </button>
        </form>
      ) : (
        <div class="dev-row-main">
          <span class="dev-row-name">
            {device.label || device.nodeId}
            {mine ? <span class="dev-tag">this device</span> : null}
          </span>
          <span class="dev-row-meta">
            enrolled{device.enrolledBy ? ` by ${device.enrolledBy}` : ''}
            {device.enrolledAt ? ` on ${when(device.enrolledAt)}` : ''}
          </span>
          {mode === 'remove' ? (
            <span class="dev-row-actions">
              <span class="dev-hint">Remove {device.label || 'this device'}? It can no longer approve.</span>
              <button type="button" class="lg-pill-btn dev-btn dev-danger" disabled={busy} onClick={() => run(() => api.remove(device.nodeId))}>
                Remove
              </button>
              <button type="button" class="lg-pill-btn dev-btn" onClick={() => setMode('view')}>
                Keep
              </button>
            </span>
          ) : (
            <span class="dev-row-actions">
              <button type="button" class="lg-pill-btn dev-btn" onClick={() => setMode('rename')}>
                Rename
              </button>
              <button type="button" class="lg-pill-btn dev-btn" onClick={() => setMode('remove')}>
                Remove
              </button>
            </span>
          )}
        </div>
      )}
      {error ? (
        <p class="dev-error" role="alert">
          {error}
        </p>
      ) : null}
    </li>
  )
}

/**
 * @param {{api: ReturnType<import('./api.js').createDevicesApi>, onClose: () => void, win?: object}} props
 */
/**
 * The computers that run agents, each with Conductor calls on or off. Hidden
 * when the hub does not offer it (a member, or an older hub).
 */
export function VoiceCallsSection({ api }) {
  const [view, setView] = useState({ phase: 'loading', devices: [] })
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const load = async () => {
    try {
      const out = await api.voiceDevices()
      setView({ phase: 'ready', devices: Array.isArray(out?.devices) ? out.devices : [] })
    } catch {
      setView({ phase: 'off', devices: [] })
    }
  }
  useEffect(() => {
    if (api.voiceDevices) load()
  }, [])
  if (!api.voiceDevices || view.phase === 'off' || (view.phase === 'ready' && !view.devices.length)) return null
  const flip = async (d) => {
    setBusy(d.nodeId)
    setError('')
    try {
      await api.setVoiceDevice(d.nodeId, !d.on)
      await load()
    } catch (err) {
      setError(err.code === 'needs_session' ? 'Turning calls on or off needs Confirm it is you on this device first.' : err.message)
    } finally {
      setBusy('')
    }
  }
  return (
    <section class="dev-section" aria-labelledby="dev-voice">
      <h3 id="dev-voice" class="dev-section-title">
        Conductor calls
      </h3>
      <p class="dev-note">
        Computers that run agents can take a Conductor call only where you turn it on here. The call's audio, and what the Conductor
        says back, go through the voice provider. What a call there sends to an agent has that computer's rights, like typing there;
        it never types into a terminal. Turning it off ends a call running there.
      </p>
      {view.phase === 'loading' ? <p class="dev-hint">Loading…</p> : null}
      <ul class="dev-list">
        {view.devices.map((d) => (
          <li class="dev-row" key={d.nodeId} data-node={d.nodeId}>
            <div class="dev-row-main">
              <span class="dev-row-name">
                {d.name}
                {d.here ? <span class="dev-tag">this device</span> : null}
              </span>
              <span class="dev-row-actions">
                <button
                  type="button"
                  class={`lg-pill-btn dev-btn${d.on ? ' dev-on' : ''}`}
                  role="switch"
                  aria-checked={d.on ? 'true' : 'false'}
                  aria-label={`Conductor calls on ${d.name}`}
                  disabled={busy === d.nodeId}
                  onClick={() => flip(d)}
                >
                  {d.on ? 'Calls on' : 'Calls off'}
                </button>
              </span>
            </div>
          </li>
        ))}
      </ul>
      {error ? (
        <p class="dev-error" role="alert">
          {error}
        </p>
      ) : null}
    </section>
  )
}

export function DevicesPanel({ api, onClose, win = globalThis }) {
  const secure = !needsHttps(win)
  const [view, setView] = useState({ phase: 'loading' })
  const [justEnrolled, setJustEnrolled] = useState(false)
  const heading = useRef(null)
  const load = async () => {
    try {
      setView({ phase: 'ready', ...(await api.list()) })
    } catch (err) {
      setView({ phase: 'error', words: err.message, temporary: err.temporary })
    }
  }
  useEffect(() => {
    load()
    heading.current?.focus({ preventScroll: true })
  }, [])

  const self = view.self ?? { nodeId: '', enrolled: false, worker: false }
  const devices = Array.isArray(view.devices) ? view.devices : []
  const mine = devices.find((d) => d.nodeId === self.nodeId)
  return (
    <div class="lg-sheet dev-sheet" role="dialog" aria-modal="true" aria-labelledby="dev-title">
      <div class="dev-head">
        <h2 id="dev-title" class="lg-sheet-title" tabIndex={-1} ref={heading}>
          Devices
        </h2>
        <button type="button" class="lg-pill-btn dev-btn" onClick={onClose}>
          Close
        </button>
      </div>
      <p class="dev-note">
        Approvals are answered only from an enrolled device: a phone or computer you use, never a machine that runs agents. Approving also needs
        Confirm it is you on that device.
      </p>
      {secure ? null : (
        <p class="dev-warn" role="alert">
          {HTTPS_WORDS}
        </p>
      )}
      {view.phase === 'loading' ? <p class="dev-hint">Loading…</p> : null}
      {view.phase === 'error' ? (
        <p class="dev-error" role="alert">
          {view.words}{' '}
          {view.temporary ? (
            <button type="button" class="lg-pill-btn dev-btn" onClick={load}>
              Try again
            </button>
          ) : null}
        </p>
      ) : null}
      {view.phase === 'ready' ? (
        <>
          <section class="dev-section" aria-labelledby="dev-self">
            <h3 id="dev-self" class="dev-section-title">
              This device
            </h3>
            {self.worker ? (
              <p class="dev-note">This device runs agents (it is a machine in Papaya), so it can never approve.</p>
            ) : self.enrolled ? (
              <>
                <p class="dev-note">
                  {justEnrolled ? 'Enrolled as ' : 'Enrolled as '}
                  <strong>{mine?.label || 'this device'}</strong>.{justEnrolled ? ' Next: Confirm it is you.' : ''}
                </p>
                <ConfirmStep api={api} secure={secure} />
              </>
            ) : (
              <EnrolForm
                api={api}
                secure={secure}
                self={self}
                onEnrolled={() => {
                  setJustEnrolled(true)
                  load()
                }}
              />
            )}
          </section>
          <section class="dev-section" aria-labelledby="dev-list">
            <h3 id="dev-list" class="dev-section-title">
              Enrolled devices
            </h3>
            {devices.length ? (
              <ul class="dev-list">
                {devices.map((d) => (
                  <DeviceRow key={d.nodeId} api={api} device={d} self={self} onChanged={load} />
                ))}
              </ul>
            ) : (
              <p class="dev-hint">No device is enrolled yet.</p>
            )}
          </section>
          <VoiceCallsSection api={api} />
        </>
      ) : null}
    </div>
  )
}
