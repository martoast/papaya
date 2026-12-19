// Starting a chat (04 4.1, owner's ruling): pick the machine and go. A list
// of the machines a chat can start on, the last one used first; the ones
// that cannot are last, disabled, with a short reason. One tap starts the
// chat at the home folder with the default model in Auto; the model, the
// permissions and the name are changed in the chat itself. The hub's refusal
// is one line under the list. Phone first (14.10): rows of at least 44 px,
// nothing to type. Esc or Close goes back, and focus returns to what opened
// it (14.6). Used in a chat window (the sidebar's New) and on its own from
// the + menu (live.js, a sheet with a grabber on small screens).
// With newProject it makes a project instead (Alex, 2026-12-19): its name,
// then the machine and model of its lead chat, the project's orchestrator;
// no brief here, the lead writes it with the person (projects.js
// startProjectLead).

import { useEffect, useMemo, useReducer, useRef, useState } from 'preact/hooks'
import { createThread, lastMachine, lastModelSelection, machineChoices, rememberMachine, rememberModelSelection, requestBody } from './newThread.js'
import { providerInstances } from '../composer/modelGroups.js'
import { ModelPicker } from '../composer/ModelPicker.jsx'
import { LazyErrorNotice, useLazyComponent } from '../lazyFallback.jsx'
import { useProjects } from '../projects/ProjectsUI.jsx'
import { currentLead, MAX_NAME, projectName, projectProblem, projectsStore, startProjectLead } from '../projects/projects.js'

const defaultLoadImportSession = () => import('./ImportSession.jsx')

// Load ImportSession lazily only when the user opens "Continue an existing session".
// Surfaces Retry / Reload / Close if the chunk fails to load.
export function LazyImportSession({ load = defaultLoadImportSession, ...props }) {
  const { Component: Comp, failed } = useLazyComponent(load, (m) => m?.ImportSession)
  if (failed) {
    return <LazyErrorNotice message="Couldn't load session import." onClose={props.onBack ?? props.onClose ?? null} />
  }
  return Comp ? <Comp {...props} /> : <p class="chat-muted" role="status">Loading…</p>
}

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
export async function startOn(machine, { create = createThread, storage = globalThis.localStorage, agent = null, selection = null, projectId = '', projectLead = false } = {}) {
  const chosen = selection || agent
  const body = requestBody(machine, chosen, projectId)
  if (projectLead && projectId) body.projectLead = true
  const thread = await create(body)
  rememberMachine(machine, storage)
  if (selection) rememberModelSelection(selection, storage)
  return { thread, body }
}

// Whether the hub holds provider accounts, from its capabilities, asked once
// a page: a hub without them answers the list 404, which the browser logs as
// an error on every chat that opens.
let accountsHeld = null
/** Seeds hubHoldsAccounts from the boot /api/capabilities response so opening a chat avoids redundant fetches. */
export function seedAccountsHeld(caps) {
  if (caps && typeof caps === 'object') accountsHeld = Promise.resolve(caps.accounts !== false)
}
function hubHoldsAccounts() {
  accountsHeld ??= fetch('/api/capabilities', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
    .then((r) => (r.ok ? r.json() : null))
    .then((c) => c?.accounts !== false)
    .catch(() => true)
  return accountsHeld
}

/** The team accounts the hub holds; none when it holds none or will not say. */
export async function fetchAccounts() {
  try {
    if (!(await hubHoldsAccounts())) return []
    const res = await fetch('/api/chat/accounts', { credentials: 'same-origin', headers: { Accept: 'application/json' } })
    if (!res.ok) return []
    const data = await res.json()
    return Array.isArray(data?.accounts) ? data.accounts : []
  } catch {
    return []
  }
}

function useAccounts(loadAccounts) {
  const [accounts, setAccounts] = useState([])
  useEffect(() => {
    let live = true
    loadAccounts().then((list) => {
      if (live) setAccounts(Array.isArray(list) ? list : [])
    })
    return () => {
      live = false
    }
  }, [])
  return accounts
}

function useSocketCaps(socket) {
  const read = () => {
    const raw = socket?.capabilities?.() ?? {}
    return {
      models: socket?.models?.() ?? [],
      providers: Array.isArray(raw.providers) ? raw.providers : null,
      usage: raw.usage && typeof raw.usage === 'object' ? raw.usage : null,
    }
  }
  const [caps, setCaps] = useState(read)
  useEffect(() => {
    if (!socket?.watchCapabilities) return
    setCaps(read())
    return socket.watchCapabilities(() => setCaps(read()))
  }, [socket])
  return caps
}

/**
 * @param {{store: object, socket?: object, onClose: () => void, onCreated?: (thread: object, body: object) => void,
 *   create?: (body: object) => Promise<object>, loadHosts?: () => Promise<object[]>, storage?: Storage,
 *   refusal?: {words: string, machine?: string, notReady?: boolean}|null, openSetupTerminal?: ((host: string) => void)|null}} props
 *   refusal: one already said (a start tried before the list showed); openSetupTerminal: a plain
 *   terminal on a machine that is not ready for chat, to set it up
 */
export function NewThread({ store, socket = null, onClose, onCreated = () => {}, onOpenExisting = null, create = createThread, loadHosts = fetchHosts, loadAccounts = fetchAccounts, storage = globalThis.localStorage, refusal: initialRefusal = null, openSetupTerminal = null, projectId: initialProject = '', newProject = false, projectLead = false, setLead = null, projects: projectsApi = projectsStore() }) {
  const shell = useShellMachines(store)
  // The project the chat starts in: the one whose + opened this, else none.
  const projects = useProjects()
  const [projectId, setProjectId] = useState(initialProject)
  const [projectNameText, setProjectNameText] = useState('')
  const nameInput = useRef(null)
  const { hosts, done } = useHosts(loadHosts)
  const connected = useSocketOpen(socket)
  const choices = done ? machineChoices(shell, hosts, lastMachine(storage)) : []
  const accounts = useAccounts(loadAccounts)
  const caps = useSocketCaps(socket)
  const previewMachine = choices.find((m) => !m.reason)?.name || lastMachine(storage) || ''
  const instances = useMemo(
    () =>
      providerInstances({
        providers: caps.providers,
        accounts,
        machine: previewMachine,
        fallbackModels: caps.models,
      }),
    [caps.providers, caps.models, accounts, previewMachine],
  )
  const manualPick = useRef(false)
  const [selection, setSelection] = useState(() => lastModelSelection(instances, storage))
  useEffect(() => {
    if (!manualPick.current) {
      setSelection(lastModelSelection(instances, storage))
    }
  }, [instances])
  const [busy, setBusy] = useState('')
  const [refusal, setRefusal] = useState(initialRefusal) // {words, machine, notReady} or null
  const [importing, setImporting] = useState(false)

  const heading = useRef(null)
  const list = useRef(null)
  // Focus: the first machine once the list is there (Enter starts it), else the heading.
  const focused = useRef(false)
  useEffect(() => {
    if (focused.current) return
    if (newProject && nameInput.current) {
      focused.current = true
      nameInput.current.focus({ preventScroll: true })
      return
    }
    const first = list.current?.querySelector('button:not([disabled])')
    if (first) {
      focused.current = true
      first.focus({ preventScroll: true })
    } else heading.current?.focus({ preventScroll: true })
  }, [choices.length])

  const onKey = (e) => {
    if (e.key === 'Escape' && !e.repeat && !e.defaultPrevented) {
      e.preventDefault()
      e.stopPropagation()
      onClose()
    }
  }
  const go = async (machine) => {
    if (busy) return
    if (newProject) return goProject(machine)
    if (projectLead) return goLead(machine)
    setBusy(machine)
    setRefusal(null)
    try {
      const { thread, body } = await startOn(machine, { create, storage, selection, projectId: projects.some((p) => p.id === projectId) ? projectId : '' })
      onCreated(thread, body)
    } catch (err) {
      setRefusal({ words: err?.words || 'The chat could not be started.', machine, notReady: err?.code === 'machine_not_ready' })
      setBusy('')
    }
  }

  // A new lead chat for the project: the current lead stops first (one lead
  // a project), and gets the role back when the new one cannot start.
  const goLead = async (machine) => {
    setBusy(machine)
    setRefusal(null)
    const before = currentLead(store?.selectShell?.()?.threads, projectId)
    try {
      if (before && setLead) await setLead(before.id, false)
    } catch (err) {
      setRefusal({ words: err?.words || 'The lead could not be changed.', machine })
      setBusy('')
      return
    }
    try {
      const { thread, body } = await startOn(machine, { create, storage, selection, projectId, projectLead: true })
      onCreated(thread, body)
    } catch (err) {
      if (before && setLead) await Promise.resolve(setLead(before.id, true)).catch(() => {})
      setRefusal({ words: err?.words || 'The lead chat could not be started.', machine, notReady: err?.code === 'machine_not_ready' })
      setBusy('')
    }
  }

  // A project and its lead chat, on machine.
  const goProject = async (machine) => {
    const problem = projectProblem({ name: projectNameText }, projects)
    if (problem) {
      setRefusal({ words: problem })
      nameInput.current?.focus({ preventScroll: true })
      return
    }
    setBusy(machine)
    setRefusal(null)
    try {
      const { thread, body } = await startProjectLead(
        { name: projectNameText, body: requestBody(machine, selection, '') },
        { save: (p) => projectsApi.save(p), create, remove: (id) => projectsApi.remove(id) },
      )
      rememberMachine(machine, storage)
      if (selection) rememberModelSelection(selection, storage)
      onCreated(thread, body)
    } catch (err) {
      setRefusal({ words: err?.words || 'The project could not be started.', machine, notReady: err?.code === 'machine_not_ready' })
      setBusy('')
    }
  }

  if (importing) {
    return (
      <section class="chat-new" aria-label="Continue an existing session" onKeyDown={onKey}>
        <LazyImportSession
          machines={choices}
          initialMachine={previewMachine}
          accounts={accounts}
          onImported={(res) => {
            if (res?.thread) onCreated(res.thread, { machine: res.thread.machineName || previewMachine })
          }}
          onOpenExisting={(tid) => {
            onClose()
            onOpenExisting?.(tid)
          }}
          onBack={() => setImporting(false)}
        />
      </section>
    )
  }

  return (
    <section class="chat-new" aria-labelledby="chat-new-title" onKeyDown={onKey}>
      <div class="chat-new-head">
        <h2 id="chat-new-title" class="chat-new-title" tabIndex={-1} ref={heading}>
          {newProject ? 'New project' : projectLead ? `New lead for ${projectName(projects, projectId) || 'the project'}` : 'Chat on which machine?'}
        </h2>
        <button type="button" class="chat-btn" onClick={onClose}>
          Close
        </button>
      </div>
      {newProject ? (
        <form
          class="chat-new-model chat-new-project-name"
          onSubmit={(e) => {
            // Enter starts the lead on the first machine that can take it
            // (a form: the sheet keeps key events from reaching the input).
            e.preventDefault()
            const first = choices.find((m) => !m.reason)
            if (first) go(first.name)
          }}
        >
          <label class="chat-meta" for="chat-new-project-name">
            Project name
          </label>
          <input
            id="chat-new-project-name"
            ref={nameInput}
            type="text"
            class="chat-new-project-input"
            aria-label="Project name"
            placeholder="Polycopy research"
            maxLength={MAX_NAME}
            value={projectNameText}
            disabled={!!busy}
            onInput={(e) => setProjectNameText(e.currentTarget.value)}
          />
          <span class="chat-new-project-hint">Its lead chat starts on the machine you pick, with this model. Tell the lead what the project is for: it writes the brief and runs the project's chats.</span>
        </form>
      ) : null}
      <div class="chat-new-model">
        <span class="chat-meta">{newProject ? 'Lead model' : 'Model'}</span>
        <ModelPicker
          instances={instances}
          usage={caps.usage}
          machine={previewMachine}
          agent={selection.agent}
          account={selection.account}
          model={selection.model}
          effort={selection.effort}
          disabled={!!busy}
          placement="bottom"
          onOpen={() => {
            fetch('/api/chat/providers/refresh', { method: 'POST', credentials: 'same-origin' }).catch(() => {})
          }}
          onSelect={(sel) => {
            manualPick.current = true
            setSelection(sel)
            rememberModelSelection(sel, storage)
          }}
        />
      </div>
      {projects.length && !newProject && !projectLead ? (
        <label class="chat-new-model chat-new-project">
          <span class="chat-meta">Project</span>
          <select class="chat-new-project-select" aria-label="Project" value={projectId} disabled={!!busy} onChange={(e) => setProjectId(e.currentTarget.value)}>
            <option value="">No project</option>
            {projects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      {!choices.length ? (
        <p class="chat-muted" role="status">
          {!connected && !shell.length ? 'Not connected to Papaya yet. The machines appear when it connects.' : 'Loading machines…'}
        </p>
      ) : null}
      <ul class="chat-new-machines" ref={list} aria-labelledby="chat-new-title">
        {choices.map((m) => (
          <li key={m.name} class="chat-new-row">
            <button type="button" class="chat-new-machine" disabled={!!m.reason || (busy && busy !== m.name) || (newProject && !projectNameText.trim())} aria-busy={busy === m.name ? 'true' : undefined} onClick={() => go(m.name)}>
              <span class="chat-new-name">{m.name}</span>
              <span class="chat-meta">{busy === m.name ? 'Starting…' : m.reason}</span>
            </button>
            {(m.reason === 'no account set up' || m.reason === 'terminal only') && openSetupTerminal ? (
              <button type="button" class="chat-btn chat-new-setup" onClick={() => openSetupTerminal(m.name)}>
                {m.reason === 'terminal only' ? 'Open terminal' : 'Open terminal to set up'}
              </button>
            ) : null}
          </li>
        ))}
      </ul>
      {choices.some((m) => !m.reason) && !newProject && !projectLead ? (
        <button type="button" class="chat-btn chat-new-import-btn" disabled={!!busy} onClick={() => setImporting(true)}>
          Continue an existing session
        </button>
      ) : null}
      {refusal ? (
        <div class="chat-new-refused" role="alert">
          <p class="chat-new-refusal">{refusal.words}</p>
          {refusal.notReady && refusal.machine && openSetupTerminal ? (
            <button type="button" class="chat-btn chat-new-setup" onClick={() => openSetupTerminal(refusal.machine)}>
              Open terminal to set up
            </button>
          ) : null}
        </div>
      ) : null}
    </section>
  )
}
