// Settings > Accounts: the provider sign-ins the hub holds, once, for every
// machine (docs/chat/19-providers.md, 19.13).
//
// - The list: each account's name, provider, masked identity and plan, a
//   badge only when it is not ok, when it was last used.
// - Per account, one switch per machine chat is allowed on. A new account is
//   on for none (empty means none, never all). Taking a grant away or
//   removing the account says what is being stopped and the hub's note: a
//   token already handed out works until it expires.
// - Add account: a name, then the provider's sign-in in another tab; the
//   person pastes the address their browser was sent back to. The sign-in
//   address, the attempt and the pasted address stay in this component's
//   memory: never in storage, the page address, a log or an error report.
// - Every change needs an enrolled device with an active session; a refusal
//   is shown in the hub's words where it happened, with Confirm it is you
//   when a session is what is missing.

import { useEffect, useRef, useState } from 'preact/hooks'
import { needsHttps, HTTPS_WORDS } from '../devices/api.js'
import { ConfirmStep } from '../devices/DevicesPanel.jsx'
import { accountsHidden } from './api.js'
import {
  DEFAULT_LABEL,
  LABEL_MAX,
  accountMeta,
  addressProblem,
  afterFinishFailure,
  changeNotice,
  chatMachines,
  countdown,
  defaultSignInMachine,
  expired,
  labelProblem,
  machineToggles,
  signInMachines,
  stateBadge,
} from './model.js'

/** A refusal where it happened: the words, and the way to a session when that is what is missing. */
function Refusal({ error, session }) {
  if (!error) return null
  return (
    <>
      <p class="dev-error" role="alert">
        {error.message}
      </p>
      {error.code === 'needs_session' && session ? <ConfirmStep api={session.api} secure={session.secure} /> : null}
    </>
  )
}

/** The time a sign-in has left. Not a live region: it changes every second. */
function Countdown({ expiresAt, onExpired, now, machine = '' }) {
  const [, tick] = useState(0)
  useEffect(() => {
    const check = () => {
      if (expired(expiresAt, now())) onExpired()
      else tick((n) => n + 1)
    }
    const id = setInterval(check, 1000)
    return () => clearInterval(id)
  }, [expiresAt])
  if (machine) {
    return (
      <p class="dev-hint acct-countdown">
        Waiting for you on <strong>{machine}</strong> · <span class="acct-time">{countdown(expiresAt, now())}</span> left
      </p>
    )
  }
  return (
    <p class="dev-hint acct-countdown">
      This sign-in expires in <span class="acct-time">{countdown(expiresAt, now())}</span>.
    </p>
  )
}

function AddAccount({ api, session, machines = [], initialMachine = '', onAdded, onCancel, now }) {
  const [step, setStep] = useState('name') // name | waiting | paste | expired | failed
  const [label, setLabel] = useState(DEFAULT_LABEL)
  const [machine, setMachine] = useState(() => initialMachine || machines[0] || '')
  const [address, setAddress] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  const [words, setWords] = useState('')
  // {attempt, mode, machine?, url?, expiresAt}: in memory only, dropped the moment it is spent.
  const [signIn, setSignIn] = useState(null)
  const first = useRef(null)
  const activeAttemptRef = useRef('')
  activeAttemptRef.current = step === 'waiting' && signIn?.attempt ? signIn.attempt : ''

  useEffect(() => {
    first.current?.focus({ preventScroll: true })
  }, [step])

  // Cancel any waiting machine sign-in if the dialog closes.
  useEffect(() => {
    return () => {
      if (activeAttemptRef.current) api.cancelSignIn(activeAttemptRef.current).catch(() => {})
    }
  }, [api])

  // Poll the hub while waiting for the remote machine's browser callback.
  useEffect(() => {
    if (step !== 'waiting' || !signIn?.attempt) return
    let stopped = false
    const attempt = signIn.attempt
    const poll = async () => {
      if (stopped) return
      try {
        const res = await api.pollSignIn(attempt)
        if (stopped) return
        if (res?.status === 'done' && res.account) {
          setSignIn(null)
          onAdded(res.account)
        } else if (res?.status === 'expired') {
          setSignIn(null)
          setStep('expired')
        } else if (res?.status === 'failed') {
          setSignIn(null)
          setWords(res.error || 'The sign-in did not finish.')
          setStep('failed')
        }
      } catch (err) {
        if (stopped) return
        if (err?.status === 404) {
          setSignIn(null)
          setWords(err.message)
          setStep('failed')
        } else if (err?.status === 403 || err?.status === 409) {
          setError(err)
        }
      }
    }
    const id = setInterval(poll, 1500)
    return () => {
      stopped = true
      clearInterval(id)
    }
  }, [step, signIn?.attempt, api, onAdded])

  const cancelWaiting = () => {
    const attempt = signIn?.attempt
    setSignIn(null)
    if (attempt) api.cancelSignIn(attempt).catch(() => {})
  }

  const start = async (e, overrideMachine) => {
    e?.preventDefault()
    if (busy) return
    const problem = labelProblem(label)
    if (problem) {
      setError({ message: problem })
      return
    }
    const targetMachine = overrideMachine !== undefined ? overrideMachine : machine
    setBusy(true)
    setError(null)
    try {
      const res = await api.startSignIn(label.trim(), targetMachine)
      if (res.mode === 'machine') {
        setSignIn({ attempt: res.attempt, mode: 'machine', machine: res.machine || targetMachine, expiresAt: res.expiresAt })
        setStep('waiting')
      } else {
        setSignIn({ attempt: res.attempt, mode: 'manual', url: res.url, expiresAt: res.expiresAt })
        setAddress('')
        setStep('paste')
      }
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }
  const switchToManual = async () => {
    cancelWaiting()
    setMachine('')
    await start(null, '')
  }
  const again = () => {
    cancelWaiting()
    setAddress('')
    setError(null)
    setWords('')
    setStep('name')
  }
  const handleCancel = () => {
    cancelWaiting()
    onCancel()
  }
  const finish = async (e) => {
    e.preventDefault()
    if (busy || !signIn) return
    const pasted = address.trim()
    const problem = addressProblem(pasted)
    if (problem) {
      // Nothing was sent: the sign-in is still waiting.
      setError({ message: problem })
      first.current?.focus({ preventScroll: true })
      return
    }
    if (expired(signIn.expiresAt, now())) {
      setSignIn(null)
      setAddress('')
      setStep('expired')
      return
    }
    // The field is emptied as it is sent; the address is kept nowhere else.
    setAddress('')
    setBusy(true)
    setError(null)
    try {
      const account = await api.finishSignIn(signIn.attempt, pasted)
      setSignIn(null)
      onAdded(account)
    } catch (err) {
      if (afterFinishFailure(err) === 'again') setError(err)
      else {
        // One try spends the attempt: it is never sent a second time.
        setSignIn(null)
        setWords(err.message)
        setStep('failed')
      }
    } finally {
      setBusy(false)
    }
  }

  if (step === 'expired' || step === 'failed') {
    return (
      <div class="dev-form acct-add" data-step={step}>
        <p class="dev-error" role="alert">
          {step === 'expired' ? 'That sign-in expired before it was finished. Nothing was added.' : words}
        </p>
        <div class="acct-actions">
          <button type="button" class="lg-pill-btn lg-pill-primary dev-btn" ref={first} onClick={again}>
            Start again
          </button>
          {machines.length > 0 ? (
            <button type="button" class="lg-pill-btn dev-btn" onClick={switchToManual}>
              Paste link manually
            </button>
          ) : null}
          <button type="button" class="lg-pill-btn dev-btn" onClick={handleCancel}>
            Cancel
          </button>
        </div>
      </div>
    )
  }
  if (step === 'waiting' && signIn) {
    return (
      <div class="dev-form acct-add" data-step="waiting">
        <p class="dev-note" role="status">
          Opened on <strong>{signIn.machine}</strong> — click Continue there.
        </p>
        <Countdown
          expiresAt={signIn.expiresAt}
          machine={signIn.machine}
          now={now}
          onExpired={() => {
            cancelWaiting()
            setError(null)
            setStep('expired')
          }}
        />
        <Refusal error={error} session={session} />
        <div class="acct-actions">
          <button type="button" class="lg-pill-btn dev-btn" ref={first} disabled={busy} onClick={handleCancel}>
            Cancel
          </button>
          <button type="button" class="lg-pill-btn dev-btn" disabled={busy} onClick={switchToManual}>
            Having trouble? Paste link
          </button>
        </div>
      </div>
    )
  }
  if (step === 'paste' && signIn) {
    return (
      <form class="dev-form acct-add" data-step="paste" onSubmit={finish}>
        <a class="lg-pill-btn lg-pill-primary dev-btn acct-open" href={signIn.url} target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer">
          Open ChatGPT sign-in
        </a>
        <p class="dev-note" id="acct-address-help">
          Sign in. Your browser will then try to open an address starting with http://127.0.0.1 and show an error page. That is expected. Copy that
          whole address from the address bar and paste it here.
        </p>
        <label class="dev-label" for="acct-address-input">
          Address you were sent to
        </label>
        <input
          id="acct-address-input"
          class="lg-field dev-input dev-code"
          name="acct-address"
          type="text"
          inputmode="url"
          value={address}
          ref={first}
          autocomplete="off"
          autocapitalize="off"
          autocorrect="off"
          spellcheck={false}
          aria-describedby="acct-address-help"
          onInput={(e) => setAddress(e.currentTarget.value)}
        />
        <Countdown
          expiresAt={signIn.expiresAt}
          now={now}
          onExpired={() => {
            setSignIn(null)
            setAddress('')
            setError(null)
            setStep('expired')
          }}
        />
        <Refusal error={error} session={session} />
        <div class="acct-actions">
          {/* Never disabled for an empty field: the field says what is missing. */}
          <button type="submit" class="lg-pill-btn lg-pill-primary dev-btn" disabled={busy}>
            {busy ? 'Finishing…' : 'Finish'}
          </button>
          <button type="button" class="lg-pill-btn dev-btn" disabled={busy} onClick={onCancel}>
            Cancel
          </button>
        </div>
      </form>
    )
  }
  return (
    <form class="dev-form acct-add" data-step="name" onSubmit={start}>
      <label class="dev-label" for="acct-label-input">
        Name of the account
      </label>
      <input
        id="acct-label-input"
        class="lg-field dev-input"
        value={label}
        ref={first}
        maxlength={LABEL_MAX}
        autocomplete="off"
        onInput={(e) => setLabel(e.currentTarget.value)}
      />
      {machines.length > 0 ? (
        <>
          <label class="dev-label" for="acct-machine-select">
            Where is ChatGPT signed in?
          </label>
          <select
            id="acct-machine-select"
            class="lg-field dev-input"
            value={machine}
            onChange={(e) => setMachine(e.currentTarget.value)}
          >
            {machines.map((m) => (
              <option key={m} value={m}>
                {m}
              </option>
            ))}
          </select>
        </>
      ) : null}
      <Refusal error={error} session={session} />
      <div class="acct-actions">
        <button type="submit" class="lg-pill-btn lg-pill-primary dev-btn" disabled={busy}>
          {busy ? 'Opening…' : machine ? `Continue on ${machine}` : 'Continue'}
        </button>
        <button type="button" class="lg-pill-btn dev-btn" onClick={handleCancel}>
          Cancel
        </button>
        {machines.length > 0 ? (
          <button type="button" class="lg-pill-btn dev-btn" disabled={busy} onClick={switchToManual}>
            Having trouble? Paste link
          </button>
        ) : null}
      </div>
    </form>
  )
}

function AccountRow({ api, account, machines, session, onChanged, now }) {
  const [mode, setMode] = useState('view') // view | remove
  const [busy, setBusy] = useState('') // a machine's name, or 'remove'
  const [error, setError] = useState(null)
  const name = account.label || 'This account'
  const badge = stateBadge(account.state)
  const toggles = machineToggles(account, machines)
  const run = async (what, fn) => {
    if (busy) return
    setBusy(what)
    setError(null)
    try {
      await fn()
    } catch (err) {
      setError(err)
    } finally {
      setBusy('')
    }
  }
  const toggle = (t) =>
    run(t.name, async () => {
      const res = t.on ? await api.revoke(account.id, t.name) : await api.grant(account.id, t.name)
      onChanged(res, t.on ? changeNotice(res, t.name) : '')
    })
  const remove = () =>
    run('remove', async () => {
      const res = await api.remove(account.id)
      onChanged(res, changeNotice(res), true)
    })
  return (
    <li class="dev-row acct-row" data-account={account.id}>
      <div class="dev-row-main">
        <span class="dev-row-name">
          {name}
          {badge ? (
            <span class="dev-tag acct-badge" data-state={account.state}>
              {badge}
            </span>
          ) : null}
        </span>
        <span class="dev-row-meta">{accountMeta(account, now())}</span>
        {mode === 'remove' ? (
          <span class="dev-row-actions">
            <span class="dev-hint">Remove {name}? Chats using it are stopped on every machine.</span>
            <button type="button" class="lg-pill-btn dev-btn dev-danger" disabled={busy === 'remove'} onClick={remove}>
              Remove
            </button>
            <button type="button" class="lg-pill-btn dev-btn" onClick={() => setMode('view')}>
              Keep
            </button>
          </span>
        ) : (
          <span class="dev-row-actions">
            <button type="button" class="lg-pill-btn dev-btn" aria-label={`Remove ${name}`} onClick={() => setMode('remove')}>
              Remove
            </button>
          </span>
        )}
      </div>
      <div class="acct-machines" role="group" aria-label={`Machines ${name} is allowed on`}>
        {toggles.map((t) => (
          <button
            key={t.name}
            type="button"
            role="switch"
            class="acct-machine"
            aria-checked={t.on ? 'true' : 'false'}
            aria-busy={busy === t.name ? 'true' : undefined}
            aria-disabled={busy ? 'true' : undefined}
            data-machine={t.name}
            title={t.stale ? `Chat is no longer allowed on ${t.name}; this can only be turned off` : undefined}
            onClick={() => toggle(t)}
          >
            <span class="acct-dot" aria-hidden="true" />
            {t.name}
          </button>
        ))}
      </div>
      {toggles.length === 0 ? (
        <p class="dev-hint">Chat is not allowed on any machine yet, so there is none to allow this account on.</p>
      ) : toggles.some((t) => t.on) ? null : (
        <p class="dev-hint acct-none">Not allowed on any machine yet.</p>
      )}
      <Refusal error={error} session={session} />
    </li>
  )
}

/**
 * @param {{api: ReturnType<import('./api.js').createAccountsApi>, devicesApi: {mintSession: () => Promise<unknown>}, onClose: () => void, win?: object, now?: () => number}} props
 */
export function AccountsPanel({ api, devicesApi, onClose, win = globalThis, now = () => Date.now() }) {
  const secure = !needsHttps(win)
  const session = { api: devicesApi, secure }
  const [view, setView] = useState({ phase: 'loading' })
  const [accounts, setAccounts] = useState([])
  const [machines, setMachines] = useState([])
  const [allMachines, setAllMachines] = useState([])
  const [notice, setNotice] = useState('')
  const [adding, setAdding] = useState(false)
  const heading = useRef(null)
  const load = async () => {
    setView({ phase: 'loading' })
    try {
      // The machines are a courtesy to the list: without them the switches of
      // existing grants are still shown.
      const [list, chat] = await Promise.all([api.list(), api.machines().catch(() => null)])
      setAccounts(Array.isArray(list?.accounts) ? list.accounts : [])
      setMachines(chatMachines(chat))
      const available = signInMachines(chat)
      setAllMachines(available)
      setView({
        phase: 'ready',
        signIn: list?.signIn === true,
        machineSignIn: list?.machineSignIn === true,
        defaultMachine: defaultSignInMachine(available, { currentMachine: list?.currentMachine, lastMachine: list?.lastMachine }),
      })
    } catch (err) {
      setView(accountsHidden(err) ? { phase: 'hidden' } : { phase: 'error', words: err.message, temporary: err.temporary })
    }
  }
  useEffect(() => {
    load()
    heading.current?.focus({ preventScroll: true })
  }, [])
  const changed = (res, words, removed) => {
    if (Array.isArray(res?.accounts)) setAccounts(res.accounts)
    setNotice(words)
    // The row that had focus is gone.
    if (removed) heading.current?.focus({ preventScroll: true })
  }
  const added = (account) => {
    setAccounts((list) => [...list.filter((a) => a.id !== account.id), account])
    setNotice('Added. Every machine can use it now.')
    setAdding(false)
    heading.current?.focus({ preventScroll: true })
  }
  return (
    <div class="lg-sheet dev-sheet acct-sheet" role="dialog" aria-modal="true" aria-labelledby="acct-title">
      <div class="dev-head">
        <h2 id="acct-title" class="lg-sheet-title" tabIndex={-1} ref={heading}>
          Accounts
        </h2>
        <button type="button" class="lg-pill-btn dev-btn" onClick={onClose}>
          Close
        </button>
      </div>
      <p class="dev-note">Sign in once here; every machine of the team uses it through Papaya. Switch a machine off to keep it out.</p>
      {secure ? null : (
        <p class="dev-warn" role="alert">
          {HTTPS_WORDS}
        </p>
      )}
      {view.phase === 'loading' ? <p class="dev-hint">Loading…</p> : null}
      {view.phase === 'hidden' ? <p class="dev-hint">This Papaya does not hold provider accounts.</p> : null}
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
        <section class="dev-section" aria-labelledby="acct-list">
          <h3 id="acct-list" class="dev-section-title">
            Provider accounts
          </h3>
          {notice ? (
            <p class="dev-note acct-notice" role="status">
              {notice}
            </p>
          ) : null}
          {accounts.length ? (
            <ul class="dev-list">
              {accounts.map((a) => (
                <AccountRow key={a.id} api={api} account={a} machines={machines} session={session} onChanged={changed} now={now} />
              ))}
            </ul>
          ) : (
            <p class="dev-hint">No account yet.</p>
          )}
          {view.signIn ? (
            adding ? (
              <AddAccount
                api={api}
                session={session}
                machines={view.machineSignIn ? allMachines : []}
                initialMachine={view.defaultMachine || ''}
                now={now}
                onAdded={added}
                onCancel={() => {
                  setAdding(false)
                  heading.current?.focus({ preventScroll: true })
                }}
              />
            ) : (
              <button type="button" class="lg-pill-btn dev-btn acct-add-btn" onClick={() => setAdding(true)}>
                Add ChatGPT account
              </button>
            )
          ) : null}
        </section>
      ) : null}
    </div>
  )
}
