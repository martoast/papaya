// Settings > Your accounts: the person's own subscriptions (myaccounts.js).

import { useEffect, useRef, useState } from 'preact/hooks'
import { accountProblem, addMyAccount, listMyAccounts, removeMyAccount } from './myaccounts.js'

export function MyAccountsPanel({ onClose, fetchImpl = globalThis.fetch }) {
  const [list, setList] = useState(null)
  const [error, setError] = useState('')
  const [label, setLabel] = useState('')
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const heading = useRef(null)
  const load = () => listMyAccounts(fetchImpl).then(setList, (err) => setError(err.message))
  useEffect(() => {
    load()
    heading.current?.focus({ preventScroll: true })
  }, [])
  const add = async (e) => {
    e.preventDefault()
    const problem = accountProblem({ label, token })
    if (problem) return setError(problem)
    setBusy(true)
    setError('')
    try {
      await addMyAccount({ label, token }, fetchImpl)
      setLabel('')
      setToken('')
      await load()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  const remove = async (id) => {
    setBusy(true)
    try {
      await removeMyAccount(id, fetchImpl)
      await load()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div class="lg-sheet dev-sheet myacct-sheet" role="dialog" aria-modal="true" aria-labelledby="myacct-title">
      <div class="dev-head">
        <h2 id="myacct-title" class="lg-sheet-title" tabIndex={-1} ref={heading}>
          Your accounts
        </h2>
        <button type="button" class="lg-pill-btn dev-btn" onClick={onClose}>
          Close
        </button>
      </div>
      <p class="dev-note">
        Your own subscription, paid by you. Your chats can run on it, and in a chat someone shared with you, you can answer with it instead of their quota (when they allow it).
      </p>
      {list === null && !error ? <p class="dev-hint">Loading…</p> : null}
      {list ? (
        list.length ? (
          <ul class="dev-list" aria-label="Your accounts">
            {list.map((a) => (
              <li key={a.id} class="dev-row" data-account={a.id}>
                <div class="dev-row-main">
                  <span class="dev-row-name">{a.label}</span>
                  <span class="dev-row-meta">
                    {a.driver === 'claude' ? 'Claude' : a.driver} · {a.state || 'ok'}
                  </span>
                  <span class="dev-row-actions">
                    <button type="button" class="lg-pill-btn dev-btn dev-danger" disabled={busy} onClick={() => remove(a.id)}>
                      Remove
                    </button>
                  </span>
                </div>
              </li>
            ))}
          </ul>
        ) : (
          <p class="dev-hint">No accounts of your own yet.</p>
        )
      ) : null}
      <form class="dev-section myacct-add" onSubmit={add}>
        <h3 class="dev-section-title">Add your Claude subscription</h3>
        <label class="dev-field">
          <span>Name</span>
          <input type="text" value={label} maxLength={60} onInput={(e) => setLabel(e.currentTarget.value)} placeholder="My Claude" />
        </label>
        <label class="dev-field">
          <span>Setup token</span>
          <input type="password" value={token} autocomplete="off" onInput={(e) => setToken(e.currentTarget.value)} placeholder="sk-ant-oat01-… (from claude setup-token)" />
        </label>
        <button type="submit" class="lg-pill-btn dev-btn" disabled={busy}>
          {busy ? 'Adding…' : 'Add'}
        </button>
      </form>
      {error ? (
        <p class="dev-error" role="alert">
          {error}
        </p>
      ) : null}
    </div>
  )
}
