// Settings > Accounts: the provider sign-ins the hub holds, once, for every
// machine on your Papaya network.
//
// - Grouped by provider: Claude, ChatGPT, Gemini.
// - Each row: label (tap to rename via PATCH), identity/plan/last-used,
//   status (OK / Needs sign-in / Refreshing), and Remove. No per-machine chips.
// - One "Add account" button -> pick Claude (paste `claude setup-token`),
//   ChatGPT (existing browser sign-in flow), or Gemini (existing CLI import).
// - Tokens, sign-in addresses, and attempts live only in component memory:
//   never in storage, the page address, a log, or an error report.

import { useEffect, useRef, useState } from 'preact/hooks'
import { needsHttps, HTTPS_WORDS } from '../devices/api.js'
import { ConfirmStep } from '../devices/DevicesPanel.jsx'
import { accountsHidden } from './api.js'
import { UsageBars } from '../usage/UsageBars.jsx'
import { limitsFor, summarize } from '../usage/usage.js'
import {
  LABEL_MAX,
  accountRowMeta,
  addressProblem,
  afterFinishFailure,
  changeNotice,
  claudeTokenProblem,
  countdown,
  defaultSignInMachine,
  expired,
  groupAccounts,
  labelProblem,
  nextAccountLabel,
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

function AddClaudeToken({ api, session, defaultLabel, onAdded, onCancel }) {
  const [label, setLabel] = useState(defaultLabel)
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  const first = useRef(null)

  useEffect(() => {
    first.current?.focus({ preventScroll: true })
  }, [])

  const save = async (e) => {
    e.preventDefault()
    if (busy) return
    const lErr = labelProblem(label)
    if (lErr) {
      setError({ message: lErr })
      return
    }
    const pasted = token.trim()
    const tErr = claudeTokenProblem(pasted)
    if (tErr) {
      setError({ message: tErr })
      return
    }
    // Clear the token field immediately as it is sent; never keep it anywhere else.
    setToken('')
    setBusy(true)
    setError(null)
    try {
      const account = await api.addToken('claude', label.trim(), pasted)
      onAdded(account)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form class="dev-form acct-add" data-provider="claude" onSubmit={save}>
      <p class="dev-note">
        On any computer signed in to that Claude account, run <code>claude setup-token</code>, then paste the token here.
      </p>
      <label class="dev-label" for="acct-claude-label">
        Name of the account
      </label>
      <input
        id="acct-claude-label"
        class="lg-field dev-input"
        value={label}
        ref={first}
        maxlength={LABEL_MAX}
        autocomplete="off"
        onInput={(e) => setLabel(e.currentTarget.value)}
      />
      <label class="dev-label" for="acct-claude-token">
        Claude setup token
      </label>
      <input
        id="acct-claude-token"
        class="lg-field dev-input dev-code"
        type="password"
        value={token}
        placeholder="sk-ant-oat01-…"
        autocomplete="off"
        autocapitalize="off"
        autocorrect="off"
        spellcheck={false}
        onInput={(e) => setToken(e.currentTarget.value)}
      />
      <Refusal error={error} session={session} />
      <div class="acct-actions">
        <button type="submit" class="lg-pill-btn lg-pill-primary dev-btn" disabled={busy}>
          {busy ? 'Saving…' : 'Save'}
        </button>
        <button type="button" class="lg-pill-btn dev-btn" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  )
}

function AddChatGPTAccount({ api, session, defaultLabel, machines = [], initialMachine = '', onAdded, onCancel, now }) {
  const [step, setStep] = useState('name') // name | waiting | paste | expired | failed
  const [label, setLabel] = useState(defaultLabel)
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
      <div class="dev-form acct-add" data-provider="codex" data-step={step}>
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
      <div class="dev-form acct-add" data-provider="codex" data-step="waiting">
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
      <form class="dev-form acct-add" data-provider="codex" data-step="paste" onSubmit={finish}>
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
    <form class="dev-form acct-add" data-provider="codex" data-step="name" onSubmit={start}>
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
          <select id="acct-machine-select" class="lg-field dev-input" value={machine} onChange={(e) => setMachine(e.currentTarget.value)}>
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

function AddGeminiAccount({ defaultMachine, onRefresh, onCancel }) {
  const host = defaultMachine || '<machine>'
  return (
    <div class="dev-form acct-add" data-provider="gemini">
      <p class="dev-note">
        Sign in to Antigravity / Gemini on a machine running Papaya, then import it from the Papaya host:
      </p>
      <code class="acct-cmd">{`papaya accounts add gemini --on ${host} --label "Gemini"`}</code>
      <div class="acct-actions">
        <button type="button" class="lg-pill-btn lg-pill-primary dev-btn" onClick={onRefresh}>
          Refresh accounts
        </button>
        <button type="button" class="lg-pill-btn dev-btn" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  )
}

function AccountRow({ api, account, session, onChanged, now, usage = null }) {
  const [mode, setMode] = useState('view') // view | rename | remove
  const [draft, setDraft] = useState(account.label || '')
  const [busy, setBusy] = useState('') // 'rename' | 'remove' | ''
  const [error, setError] = useState(null)
  const inputRef = useRef(null)

  const name = account.label || 'This account'
  const badge = stateBadge(account.state)
  const meta = accountRowMeta(account, now())

  useEffect(() => {
    if (mode === 'rename') inputRef.current?.focus({ preventScroll: true })
  }, [mode])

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

  const startRename = () => {
    setDraft(account.label || '')
    setError(null)
    setMode('rename')
  }

  const saveRename = (e) => {
    e.preventDefault()
    const problem = labelProblem(draft)
    if (problem) {
      setError({ message: problem })
      return
    }
    const next = draft.trim()
    if (next === (account.label || '')) {
      setMode('view')
      return
    }
    run('rename', async () => {
      const res = await api.rename(account.id, next)
      setMode('view')
      onChanged(res, '', false)
    })
  }

  const remove = () =>
    run('remove', async () => {
      const res = await api.remove(account.id)
      onChanged(res, changeNotice(res), true)
    })

  return (
    <li class="dev-row acct-row" data-account={account.id}>
      {mode === 'rename' ? (
        <form class="dev-row-edit" onSubmit={saveRename}>
          <input
            ref={inputRef}
            class="lg-field dev-input"
            aria-label="Account name"
            value={draft}
            maxlength={LABEL_MAX}
            autocomplete="off"
            onInput={(e) => setDraft(e.currentTarget.value)}
            onKeyDown={(e) => {
              if (e.key === 'Escape') {
                e.stopPropagation()
                setMode('view')
                setError(null)
              }
            }}
          />
          <button type="submit" class="lg-pill-btn lg-pill-primary dev-btn" disabled={busy === 'rename'}>
            {busy === 'rename' ? 'Saving…' : 'Save'}
          </button>
          <button
            type="button"
            class="lg-pill-btn dev-btn"
            disabled={busy === 'rename'}
            onClick={() => {
              setMode('view')
              setError(null)
            }}
          >
            Cancel
          </button>
        </form>
      ) : (
        <div class="dev-row-main">
          <button type="button" class="acct-name-btn" title="Rename account" onClick={startRename}>
            <span>{name}</span>
          </button>
          {badge ? (
            <span class="dev-tag acct-badge" data-state={account.state}>
              {badge}
            </span>
          ) : (
            <span class="dev-tag acct-status-ok" data-state="ok">
              OK
            </span>
          )}
          {meta ? <span class="dev-row-meta">{meta}</span> : null}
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
      )}
      <UsageBars summary={summarize(limitsFor(usage, `hub:${account.id}`), now())} class="acct-usage" />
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
  const [allMachines, setAllMachines] = useState([])
  const [notice, setNotice] = useState('')
  // '' (closed) | 'pick' (choose provider) | 'claude' | 'codex' | 'gemini'
  const [addMode, setAddMode] = useState('')
  const heading = useRef(null)
  // Every account's usage limits: read again as the panel opens (at most
  // every 30 s per account, on the hub), then fetched while it stays open.
  const [usage, setUsage] = useState(null)
  useEffect(() => {
    if (!api.usage) return
    let live = true
    const get = () =>
      api
        .usage()
        .then((r) => live && r && typeof r.usage === 'object' && setUsage(r.usage))
        .catch(() => {})
    api.refreshUsage?.().catch(() => {})
    get()
    const again = setTimeout(get, 4000) // the fresh reading
    const every = setInterval(get, 60000)
    return () => {
      live = false
      clearTimeout(again)
      clearInterval(every)
    }
  }, [api])

  const load = async () => {
    setView({ phase: 'loading' })
    try {
      const [list, chat] = await Promise.all([api.list(), api.machines().catch(() => null)])
      setAccounts(Array.isArray(list?.accounts) ? list.accounts : [])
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
    if (words) setNotice(words)
    if (removed) heading.current?.focus({ preventScroll: true })
  }

  const added = (account) => {
    setAccounts((list) => [...list.filter((a) => a.id !== account.id), account])
    setNotice('Added. Every machine on your Papaya network can use it now.')
    setAddMode('')
    heading.current?.focus({ preventScroll: true })
  }

  const closeAdd = () => {
    setAddMode('')
    heading.current?.focus({ preventScroll: true })
  }

  const groups = groupAccounts(accounts)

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
      <p class="dev-note">Sign in once here. Every machine on your Papaya network uses these accounts.</p>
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
          <div class="mach-list-head">
            <h3 id="acct-list" class="dev-section-title">
              Provider accounts
            </h3>
            {!addMode ? (
              <button type="button" class="lg-pill-btn lg-pill-primary dev-btn" onClick={() => setAddMode('pick')}>
                Add account
              </button>
            ) : null}
          </div>

          {notice ? (
            <p class="dev-note acct-notice" role="status">
              {notice}
            </p>
          ) : null}

          {addMode === 'pick' ? (
            <div class="dev-form acct-add" data-step="pick">
              <p class="dev-note">Choose a provider to add:</p>
              <div class="acct-provider-pick">
                <button type="button" class="lg-pill-btn dev-btn acct-provider-btn" onClick={() => setAddMode('claude')}>
                  Claude
                </button>
                {view.signIn ? (
                  <button type="button" class="lg-pill-btn dev-btn acct-provider-btn" onClick={() => setAddMode('codex')}>
                    ChatGPT
                  </button>
                ) : null}
                <button type="button" class="lg-pill-btn dev-btn acct-provider-btn" onClick={() => setAddMode('gemini')}>
                  Gemini
                </button>
                <button type="button" class="lg-pill-btn dev-btn" onClick={closeAdd}>
                  Cancel
                </button>
              </div>
            </div>
          ) : null}

          {addMode === 'claude' ? (
            <AddClaudeToken
              api={api}
              session={session}
              defaultLabel={nextAccountLabel('claude', accounts)}
              onAdded={added}
              onCancel={closeAdd}
            />
          ) : null}

          {addMode === 'codex' ? (
            <AddChatGPTAccount
              api={api}
              session={session}
              defaultLabel={nextAccountLabel('codex', accounts)}
              machines={view.machineSignIn ? allMachines : []}
              initialMachine={view.machineSignIn ? view.defaultMachine || '' : ''}
              now={now}
              onAdded={added}
              onCancel={closeAdd}
            />
          ) : null}

          {addMode === 'gemini' ? (
            <AddGeminiAccount
              defaultMachine={view.defaultMachine || ''}
              onRefresh={async () => {
                setAddMode('')
                await load()
              }}
              onCancel={closeAdd}
            />
          ) : null}

          <div class="acct-groups">
            {groups.map((g) => (
              <div key={g.driver} class="acct-group" data-provider-group={g.driver}>
                <div class="acct-group-head">
                  <h4 class="acct-group-title">{g.name}</h4>
                </div>
                {g.accounts.length ? (
                  <ul class="dev-list">
                    {g.accounts.map((a) => (
                      <AccountRow key={a.id} api={api} account={a} session={session} onChanged={changed} now={now} usage={usage} />
                    ))}
                  </ul>
                ) : (
                  <div class="acct-empty">
                    <span>No {g.emptyLabel} account yet</span>
                    {g.driver !== 'codex' || view.signIn ? (
                      <button
                        type="button"
                        class="lg-pill-btn dev-btn"
                        aria-label={`Add ${g.name} account`}
                        onClick={() => setAddMode(g.driver)}
                      >
                        Add
                      </button>
                    ) : null}
                  </div>
                )}
              </div>
            ))}
          </div>
        </section>
      ) : null}
    </div>
  )
}
