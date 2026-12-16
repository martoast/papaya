// Settings > Linked Papayas: another person's own Papaya, linked by both
// admins, lets their agents and yours message each other (never read or
// drive each other's chats). The list shows each link's status as the hub
// checks it now; this hub's own address and owner are what to give the
// other admin.

import { useEffect, useRef, useState } from 'preact/hooks'
import { agentAddress, defaultLabel, linkProblem, statusBadge } from './model.js'

function LinkRow({ api, link, onChanged }) {
  const [mode, setMode] = useState('view')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const badge = statusBadge(link.status)

  const run = async (fn) => {
    setBusy(true)
    setError('')
    try {
      await fn()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <li class="dev-row link-row" data-link={link.id} data-status={link.status}>
      <div class="dev-row-main">
        <span class="dev-row-name">{link.label}</span>
        <span class="dev-tag link-badge" data-tone={badge.tone}>
          {badge.text}
        </span>
        <span class="dev-row-meta">
          <code>{link.url}</code> · {link.owner}
          {link.reachTeam ? ' · team chats too' : ''}
        </span>
        {mode === 'remove' ? (
          <span class="dev-row-actions">
            <span class="dev-hint">Remove {link.label}? Its agents and yours stop reaching each other at once.</span>
            <button
              type="button"
              class="lg-pill-btn dev-btn dev-danger"
              disabled={busy}
              onClick={() =>
                run(async () => {
                  await api.remove(link.id)
                  onChanged({ removed: link.id })
                })
              }
            >
              Remove
            </button>
            <button type="button" class="lg-pill-btn dev-btn" onClick={() => setMode('view')}>
              Keep
            </button>
          </span>
        ) : (
          <span class="dev-row-actions">
            <button
              type="button"
              class="lg-pill-btn dev-btn"
              disabled={busy}
              title="Let its agents message your team members' chats too, and your members' agents message it"
              onClick={() =>
                run(async () => {
                  const next = await api.setReachTeam(link.id, !link.reachTeam)
                  onChanged({ link: next })
                })
              }
            >
              {link.reachTeam ? 'Your chats only' : 'Include team'}
            </button>
            <button type="button" class="lg-pill-btn dev-btn" aria-label={`Remove ${link.label}`} onClick={() => setMode('remove')}>
              Remove
            </button>
          </span>
        )}
        {link.detail ? <span class="dev-hint link-detail">{link.detail}</span> : null}
        {link.status === 'active' ? (
          <span class="dev-hint link-detail">
            Agents write <code>{agentAddress(link.label)}</code> to reach its agents.
          </span>
        ) : null}
      </div>
      {error ? (
        <p class="dev-error" role="alert">
          {error}
        </p>
      ) : null}
    </li>
  )
}

function AddLink({ api, self, onAdded, onCancel }) {
  const [url, setUrl] = useState('')
  const [label, setLabel] = useState('')
  const [owner, setOwner] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const first = useRef(null)
  useEffect(() => first.current?.focus({ preventScroll: true }), [])

  const save = async (e) => {
    e.preventDefault()
    const problem = linkProblem({ url, label, owner }, self)
    if (problem) {
      setError(problem)
      return
    }
    setBusy(true)
    setError('')
    try {
      onAdded(await api.add({ url: url.trim(), label: label.trim().toLowerCase(), owner: owner.trim() }))
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form class="dev-form" onSubmit={save}>
      <p class="dev-note">
        Ask the other admin for their Papaya’s address and owner, and give them yours (above). The link works once you have both added each other.
      </p>
      <label class="dev-label" for="link-url">
        Their Papaya’s address
      </label>
      <input
        id="link-url"
        ref={first}
        class="lg-field dev-input"
        placeholder="https://papaya.tail1234.ts.net"
        value={url}
        autocomplete="off"
        onInput={(e) => setUrl(e.currentTarget.value)}
      />
      <label class="dev-label" for="link-owner">
        Its owner (their tailnet login)
      </label>
      <input
        id="link-owner"
        class="lg-field dev-input"
        placeholder="someone@example.com"
        value={owner}
        maxlength={200}
        autocomplete="off"
        onInput={(e) => setOwner(e.currentTarget.value)}
      />
      <label class="dev-label" for="link-label">
        Short name (agents write name@short-name)
      </label>
      <input
        id="link-label"
        class="lg-field dev-input"
        placeholder={defaultLabel(url) || 'their-papaya'}
        value={label}
        maxlength={32}
        autocomplete="off"
        onInput={(e) => setLabel(e.currentTarget.value)}
      />
      {error ? (
        <p class="dev-error" role="alert">
          {error}
        </p>
      ) : null}
      <div class="link-actions">
        <button type="button" class="lg-pill-btn dev-btn" onClick={onCancel}>
          Cancel
        </button>
        <button type="submit" class="lg-pill-btn lg-pill-primary dev-btn" disabled={busy}>
          {busy ? 'Linking…' : 'Link'}
        </button>
      </div>
    </form>
  )
}

export function LinksPanel({ api, onClose }) {
  const [view, setView] = useState({ phase: 'loading' })
  const [adding, setAdding] = useState(false)
  const heading = useRef(null)

  const load = async () => {
    try {
      const v = await api.list()
      setView({ phase: 'ready', self: v.self || {}, links: v.links || [] })
    } catch (err) {
      setView({ phase: 'error', error: err.message })
    }
  }

  useEffect(() => {
    load()
    heading.current?.focus({ preventScroll: true })
  }, [])

  const changed = ({ link, removed }) => {
    setView((v) => {
      let links = v.links || []
      if (removed) links = links.filter((l) => l.id !== removed)
      if (link) links = [...links.filter((l) => l.id !== link.id), link]
      return { ...v, links }
    })
    if (removed) heading.current?.focus({ preventScroll: true })
  }

  return (
    <div class="lg-sheet dev-sheet link-sheet" role="dialog" aria-modal="true" aria-labelledby="link-title">
      <div class="dev-head">
        <h2 id="link-title" class="lg-sheet-title" tabIndex={-1} ref={heading}>
          Linked Papayas
        </h2>
        <button type="button" class="lg-pill-btn dev-btn" onClick={onClose}>
          Close
        </button>
      </div>
      <p class="dev-note">
        Link another person’s own Papaya so your agents and theirs can message each other and wait for each other’s answers. Neither side sees the other’s chats, terminals or machines.
      </p>
      {view.phase === 'loading' ? <p class="dev-hint">Checking links…</p> : null}
      {view.phase === 'error' ? (
        <p class="dev-error" role="alert">
          {view.error}
        </p>
      ) : null}
      {view.phase === 'ready' ? (
        <>
          <section class="dev-section link-self" aria-labelledby="link-self-title">
            <h3 id="link-self-title" class="dev-section-title">
              This Papaya
            </h3>
            <p class="dev-note">
              Address: <code>{view.self.url || 'unknown'}</code>
              <br />
              Owner: <code>{view.self.owner || 'unknown'}</code>
            </p>
          </section>
          <section class="dev-section" aria-labelledby="link-list-title">
            <h3 id="link-list-title" class="dev-section-title">
              Links
            </h3>
            {view.links.length ? (
              <ul class="dev-list">
                {view.links.map((l) => (
                  <LinkRow key={l.id} api={api} link={l} onChanged={changed} />
                ))}
              </ul>
            ) : (
              <p class="dev-hint">No linked Papayas yet.</p>
            )}
            {adding ? (
              <AddLink
                api={api}
                self={view.self}
                onAdded={(link) => {
                  changed({ link })
                  setAdding(false)
                }}
                onCancel={() => setAdding(false)}
              />
            ) : (
              <div class="link-actions">
                <button type="button" class="lg-pill-btn dev-btn" onClick={load}>
                  Check again
                </button>
                <button type="button" class="lg-pill-btn lg-pill-primary dev-btn" onClick={() => setAdding(true)}>
                  Link a Papaya
                </button>
              </div>
            )}
          </section>
        </>
      ) : null}
    </div>
  )
}
