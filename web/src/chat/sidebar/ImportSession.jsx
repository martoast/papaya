// Phone-first picker for "Continue an existing session" (NewThread) and
// "Move to chat" on a terminal tab.

import './importSession.css'
import { useEffect, useState } from 'preact/hooks'
import { agentBadge, importSession, relativeAge, scanSessions, sortForTab } from './importSession.js'

/**
 * @param {{
 *   machines: Array<{name: string, reason?: string}>,
 *   initialMachine?: string,
 *   accounts?: Array<{id: string, driver: string, label: string}>,
 *   tab?: {id: string, name: string, host: string}|null,
 *   onImported: (result: {thread: object, sourceTabId?: string}) => void,
 *   onOpenExisting?: (threadId: string) => void,
 *   onBack: () => void,
 * }} props
 */
export function ImportSession({
  machines = [],
  initialMachine = '',
  accounts = [],
  tab = null,
  onImported,
  onOpenExisting = null,
  onBack,
}) {
  const usable = machines.filter((m) => !m.reason)
  const [machine, setMachine] = useState(() => tab?.host || initialMachine || usable[0]?.name || '')
  const [sessions, setSessions] = useState([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [picked, setPicked] = useState(null) // session selected for name/account/live-guard confirmation
  const [chatName, setChatName] = useState(() => tab?.name || '')
  const [account, setAccount] = useState('') // '' => machine's own sign-in
  const [busy, setBusy] = useState(false)
  const [liveGuard, setLiveGuard] = useState(null) // { message, tmuxSession, tmuxPane, livePid }

  const load = async (target) => {
    if (!target) return
    setLoading(true)
    setError('')
    setLiveGuard(null)
    try {
      const list = await scanSessions(target)
      const sorted = sortForTab(list, tab)
      setSessions(sorted)
      if (tab && sorted.length > 0 && !picked) {
        const match = sorted.find(
          (s) =>
            (tab.id && s.tabId === tab.id) ||
            (tab.name && s.tmuxSession && s.tmuxSession.toLowerCase() === tab.name.toLowerCase()),
        )
        if (match) {
          setPicked(match)
          setChatName(tab.name || match.title || '')
        }
      }
    } catch (err) {
      setError(err?.message || 'Could not scan sessions on that machine.')
      setSessions([])
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    if (machine) load(machine)
  }, [machine])

  const doImport = async (sess, { stopTab = false } = {}) => {
    if (busy || !sess) return
    setBusy(true)
    setError('')
    setLiveGuard(null)
    try {
      const res = await importSession({
        machine,
        agent: sess.agent,
        sessionId: sess.id,
        cwd: sess.cwd || '',
        configDir: sess.configDir || '',
        name: chatName.trim() || tab?.name || '',
        account, // '' keeps the machine's own sign-in
        stopTab,
        tabId: tab?.id || sess.tabId || '',
      })
      onImported(res)
    } catch (err) {
      if (err?.code === 'session_live') {
        setPicked(sess)
        setLiveGuard({
          message: err.message,
          tmuxSession: err.tmuxSession || sess.tmuxSession || '',
          tmuxPane: err.tmuxPane || sess.tmuxPane || '',
          livePid: err.livePid || sess.livePid || 0,
        })
      } else {
        setError(err?.message || 'Could not import that session.')
      }
    } finally {
      setBusy(false)
    }
  }

  const providerAccounts = picked ? accounts.filter((a) => a.driver === picked.agent) : []

  return (
    <div class="imp-panel" data-import-panel="true">
      <div class="chat-new-head">
        <h2 class="chat-new-title">{tab ? `Move “${tab.name || tab.host}” to chat` : 'Continue an existing session'}</h2>
        <button type="button" class="chat-btn" onClick={onBack}>
          {tab ? 'Close' : 'Back'}
        </button>
      </div>

      {!tab && usable.length > 1 ? (
        <div class="imp-machine-bar">
          <label class="chat-meta" for="imp-machine-select">
            Machine
          </label>
          <select id="imp-machine-select" class="imp-select" value={machine} onChange={(e) => setMachine(e.currentTarget.value)}>
            {usable.map((m) => (
              <option key={m.name} value={m.name}>
                {m.name}
              </option>
            ))}
          </select>
        </div>
      ) : null}

      {picked ? (
        <div class="imp-confirm">
          <p class="imp-confirm-title">
            <span class="imp-badge" data-agent={picked.agent}>
              {agentBadge(picked.agent)}
            </span>{' '}
            <strong>{picked.title || picked.firstUser || picked.id}</strong>
          </p>
          {picked.cwd ? <p class="chat-meta imp-cwd">{picked.cwd}</p> : null}

          <label class="imp-field-label" for="imp-name-input">
            Chat name (optional)
          </label>
          <input
            id="imp-name-input"
            class="imp-input"
            value={chatName}
            maxlength={64}
            placeholder={picked.title || 'e.g. Neon'}
            onInput={(e) => setChatName(e.currentTarget.value)}
          />

          <label class="imp-field-label" for="imp-acct-select">
            Account
          </label>
          <select id="imp-acct-select" class="imp-select" value={account} onChange={(e) => setAccount(e.currentTarget.value)}>
            <option value="">This machine&apos;s own sign-in (default)</option>
            {providerAccounts.map((a) => (
              <option key={a.id} value={`hub:${a.id}`}>
                {a.label} (Papaya account)
              </option>
            ))}
          </select>

          {liveGuard || picked.live ? (
            <div class="imp-guard" role="alert">
              <p class="imp-guard-text">
                {liveGuard?.message ||
                  `This session is currently running${picked.tmuxSession ? ` in tab “${picked.tmuxSession}”` : ' in a terminal'}. Stop the agent there before resuming it in chat so messages are never lost.`}
              </p>
              <div class="imp-actions">
                <button
                  type="button"
                  class="chat-btn imp-primary"
                  disabled={busy}
                  onClick={() => doImport(picked, { stopTab: true })}
                >
                  {busy ? 'Stopping & importing…' : 'Stop agent & move to chat'}
                </button>
                <button type="button" class="chat-btn" disabled={busy} onClick={() => doImport(picked, { stopTab: false })}>
                  I exited it — import now
                </button>
              </div>
            </div>
          ) : (
            <div class="imp-actions">
              <button type="button" class="chat-btn imp-primary" disabled={busy} onClick={() => doImport(picked)}>
                {busy ? 'Importing…' : 'Import & resume in chat'}
              </button>
              <button type="button" class="chat-btn" disabled={busy} onClick={() => setPicked(null)}>
                Choose another
              </button>
            </div>
          )}

          {error ? (
            <p class="chat-new-refusal" role="alert">
              {error}
            </p>
          ) : null}
        </div>
      ) : (
        <>
          {loading ? (
            <p class="chat-muted" role="status">
              Scanning sessions on {machine}…
            </p>
          ) : null}
          {error ? (
            <p class="chat-new-refusal" role="alert">
              {error}
            </p>
          ) : null}
          {!loading && !error && sessions.length === 0 ? (
            <p class="chat-muted">No recent Claude, Codex, or Gemini sessions found on {machine}.</p>
          ) : null}
          <ul class="imp-list">
            {sessions.map((s) => (
              <li key={`${s.agent}:${s.id}`} class="imp-li">
                <button
                  type="button"
                  class="imp-row"
                  data-session-id={s.id}
                  onClick={() => {
                    if (s.alreadyImported && s.threadId && onOpenExisting) {
                      onOpenExisting(s.threadId)
                      return
                    }
                    setPicked(s)
                    setChatName(tab?.name || s.tabName || s.tmuxSession || s.title || '')
                    setLiveGuard(null)
                    setError('')
                  }}
                >
                  <span class="imp-row-top">
                    <span class="imp-badge" data-agent={s.agent}>
                      {agentBadge(s.agent)}
                    </span>
                    <span class="imp-title">{s.title || s.firstUser || s.id}</span>
                    <span class="chat-meta">{relativeAge(s.updatedAt)}</span>
                  </span>
                  <span class="imp-row-sub">
                    <span class="chat-meta imp-cwd">
                      {s.cwd || ''}
                      {s.configDir ? ` · ${s.configDir.split('/').pop()}` : ''}
                    </span>
                    {s.alreadyImported ? (
                      <span class="imp-tag imp-tag-done">Imported · Open</span>
                    ) : s.live ? (
                      <span class="imp-tag imp-tag-live">Live{s.tabName || s.tmuxSession ? ` · ${s.tabName || s.tmuxSession}` : ''}</span>
                    ) : null}
                  </span>
                </button>
              </li>
            ))}
          </ul>
        </>
      )}
    </div>
  )
}
