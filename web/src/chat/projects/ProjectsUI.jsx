// Projects in the sidebar (projects.js; Alex, 2026-12-19, as T3 Code's):
// a project's heading (fold, its chats' count, + for a new chat in it, a menu
// to edit or delete it) with its chats under it; the sheet that makes or
// edits a project (name and brief); the sheet that moves a chat to another
// project. Shared by the desktop sidebar and the phone's Chats.

import './projects.css'
import { createPortal } from 'preact/compat'
import { useEffect, useReducer, useState } from 'preact/hooks'
import { Sheet } from '../sheet/Sheet.jsx'
import { RowActions } from '../sidebar/RowActions.jsx'
import { Markdown } from '../markdown/Markdown.jsx'
import { briefByline, currentLead, leadItems, isFolded, MAX_BRIEF, MAX_NAME, projectChipText, projectProblem, projectsStore, setFolded } from './projects.js'

/** The page's projects, kept current. */
export function useProjects(store = projectsStore()) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => store.subscribe(bump), [store])
  return store.list()
}

/** Whether a project's group is folded, remembered in this browser. */
export function useFold(id) {
  const [folded, set] = useState(() => isFolded(id))
  const toggle = () =>
    set((f) => {
      setFolded(id, !f)
      return !f
    })
  return [folded, toggle]
}

const FolderIcon = () => (
  <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round" aria-hidden="true">
    <path d="M1.8 4.2a1 1 0 0 1 1-1h3.4l1.4 1.6h5.6a1 1 0 0 1 1 1v6.4a1 1 0 0 1-1 1H2.8a1 1 0 0 1-1-1z" />
  </svg>
)

export const DELETE_PROJECT_TEXT = (name) => `Delete the project “${name}”? Its chats stay, outside any project.`

/**
 * A project's group: its heading and, unless folded, its chats (children).
 * @param {{project: object, count: number, onNew: () => void, onEdit: () => void, onDelete: () => void, children: any, phone?: boolean}} p
 */
export function ProjectGroup({ project, count, onNew, onEdit, onDelete, onOpenLead = null, onChangeLead = null, onShare = null, children, phone = false }) {
  const [folded, toggle] = useFold(project.id)
  // With a lead, the name opens the lead's chat (the project's session) and
  // the chevron folds; without one, the whole heading folds.
  const lead = Boolean(project.leadId && onOpenLead)
  const items = [
    { id: 'new', label: 'New chat here', onSelect: onNew },
    { id: 'edit', label: 'Edit project', onSelect: onEdit },
    ...(onChangeLead ? [{ id: 'lead', label: 'Change lead…', onSelect: onChangeLead }] : []),
    ...(onShare ? [{ id: 'share', label: 'Share…', onSelect: onShare }] : []),
    { id: 'delete', label: 'Delete project', danger: true, onSelect: onDelete },
  ]
  return (
    <section class="nav-project-group" data-project={project.id} data-phone={phone ? 'true' : undefined} aria-label={`Project ${project.name}`}>
      <ul class="nav-list">
        <RowActions label={project.name} items={items} confirm={{ text: DELETE_PROJECT_TEXT(project.name), action: 'Delete', onConfirm: onDelete }}>
          {(rowProps) => (
            <div class="nav-project-head-row">
              {lead ? (
                <>
                  <button type="button" class="nav-icon nav-project-fold" aria-expanded={folded ? 'false' : 'true'} aria-label={`${folded ? 'Show' : 'Hide'} the chats of ${project.name}`} onClick={toggle}>
                    <span class="nav-chevron" aria-hidden="true">
                      {folded ? '›' : '⌄'}
                    </span>
                  </button>
                  <button type="button" class="nav-shelf-head nav-project-head" title={project.brief ? project.brief.slice(0, 300) : `Open the lead of ${project.name}`} onClick={() => onOpenLead(project.leadId)} {...rowProps}>
                    <FolderIcon />
                    <span class="nav-project-title">{project.name}</span>
                    <span class="nav-shelf-count">{count}</span>
                  </button>
                </>
              ) : (
                <button type="button" class="nav-shelf-head nav-project-head" aria-expanded={folded ? 'false' : 'true'} title={project.brief ? project.brief.slice(0, 300) : undefined} onClick={toggle} {...rowProps}>
                  <span class="nav-chevron" aria-hidden="true">
                    {folded ? '›' : '⌄'}
                  </span>
                  <FolderIcon />
                  <span class="nav-project-title">{project.name}</span>
                  <span class="nav-shelf-count">{count}</span>
                </button>
              )}
              <button type="button" class="nav-icon nav-project-add" aria-label={`New chat in ${project.name}`} title={`New chat in ${project.name}`} onClick={onNew}>
                +
              </button>
            </div>
          )}
        </RowActions>
      </ul>
      {folded ? null : count ? <ul class={phone ? 'ph-list nav-project-chats' : 'nav-list nav-project-chats'}>{children}</ul> : <p class="nav-project-empty">No chats yet. Start one with +.</p>}
    </section>
  )
}

/**
 * The sheet that makes a project (project null) or edits one.
 * @param {{project: object|null, projects: object[], onSave: (p: object) => Promise<any>, onDelete?: ((p: object) => Promise<any>)|null, onClose: () => void}} p
 */
export function ProjectEditor({ project, projects, onSave, onDelete = null, onClose }) {
  const [name, setName] = useState(project?.name ?? '')
  const [brief, setBrief] = useState(project?.brief ?? '')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [confirming, setConfirming] = useState(false)
  // A brief the lead wrote reads as the page; the person can still edit it.
  const [editingBrief, setEditingBrief] = useState(!project || !project.brief?.trim())
  const save = async (e) => {
    e?.preventDefault?.()
    const problem = projectProblem({ name, brief }, projects, project?.id ?? '')
    if (problem) return setError(problem)
    setBusy(true)
    setError('')
    try {
      await onSave({ id: project?.id ?? '', name: name.trim(), brief })
      onClose()
    } catch (err) {
      setError(String(err?.words || err?.message || 'That did not work.'))
      setBusy(false)
    }
  }
  const del = async () => {
    setBusy(true)
    try {
      await onDelete(project)
      onClose()
    } catch (err) {
      setError(String(err?.words || err?.message || 'That did not work.'))
      setBusy(false)
      setConfirming(false)
    }
  }
  return createPortal(
    <Sheet open onClose={onClose} title={project ? 'Edit project' : 'New project'} detent={0.75}>
      <form class="project-form" onSubmit={save}>
        <label class="project-field">
          <span class="project-label">Name</span>
          <input class="project-input" value={name} maxLength={MAX_NAME} placeholder="Polycopy research" onInput={(e) => setName(e.currentTarget.value)} disabled={busy} data-sheet-focus />
        </label>
        {project ? (
          editingBrief ? (
            <label class="project-field">
              <span class="project-label">Brief</span>
              <span class="project-hint">What the project is for, its scope and rules. Its lead writes it as you talk; every agent in it gets it when it joins and when it changes. Markdown.</span>
              <textarea class="project-input project-brief" value={brief} maxLength={MAX_BRIEF} rows={8} onInput={(e) => setBrief(e.currentTarget.value)} disabled={busy} />
            </label>
          ) : (
            <div class="project-field">
              <span class="project-label">Brief</span>
              <span class="project-brief-by">{briefByline(project)}</span>
              <div class="project-brief-view">
                <Markdown text={brief} />
              </div>
              <button type="button" class="chat-btn project-edit-brief" onClick={() => setEditingBrief(true)} disabled={busy}>
                Edit brief
              </button>
            </div>
          )
        ) : null}
        {error ? (
          <p class="project-error" role="alert">
            {error}
          </p>
        ) : null}
        {confirming ? (
          <div class="project-confirm" role="alertdialog" aria-label={DELETE_PROJECT_TEXT(project.name)}>
            <p>{DELETE_PROJECT_TEXT(project.name)}</p>
            <div class="project-actions">
              <button type="button" class="chat-btn" onClick={() => setConfirming(false)} disabled={busy}>
                Cancel
              </button>
              <button type="button" class="chat-btn project-danger" onClick={del} disabled={busy}>
                Delete
              </button>
            </div>
          </div>
        ) : (
          <div class="project-actions">
            {project && onDelete ? (
              <button type="button" class="chat-btn project-danger project-delete" onClick={() => setConfirming(true)} disabled={busy}>
                Delete
              </button>
            ) : null}
            <button type="button" class="chat-btn" onClick={onClose} disabled={busy}>
              Cancel
            </button>
            <button type="submit" class="chat-btn chat-btn-primary" disabled={busy}>
              {busy ? 'Saving…' : 'Save'}
            </button>
          </div>
        )}
      </form>
    </Sheet>,
    document.body,
  )
}

/**
 * The sheet that moves a chat to a project, or out of any.
 * @param {{row: object, projects: object[], onMove: (projectId: string) => Promise<any>, onClose: () => void}} p
 */
export function MoveToProject({ row, projects, onMove, onClose, onCreate = null }) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const [naming, setNaming] = useState(!projects.length && Boolean(onCreate))
  const [name, setName] = useState('')
  // A new project made right here, and the chat moved into it (Alex: on the
  // phone, with no project yet, there was no way to start one from a chat).
  const create = async (e) => {
    e?.preventDefault?.()
    const n = name.trim()
    if (!n || busy) return
    setBusy('new')
    setError('')
    try {
      const p = await onCreate({ name: n, brief: '' })
      await onMove(p.id)
      onClose()
    } catch (err) {
      setError(String(err?.words || err?.message || 'That did not work.'))
      setBusy('')
    }
  }
  const pick = async (id) => {
    if (id === (row.projectId || '')) return onClose()
    setBusy(id || 'none')
    setError('')
    try {
      await onMove(id)
      onClose()
    } catch (err) {
      setError(String(err?.words || err?.message || 'That did not work.'))
      setBusy('')
    }
  }
  const choices = [...projects.map((p) => ({ id: p.id, name: p.name })), { id: '', name: 'No project' }]
  return createPortal(
    <Sheet open onClose={onClose} title={`Move “${row.title}” to a project`} detent={0.6}>
      <ul class="project-moves" aria-label="Projects">
        {choices.map((c) => {
          const here = c.id === (row.projectId || '')
          return (
            <li key={c.id || 'none'}>
              <button type="button" class="project-move" aria-current={here ? 'true' : undefined} disabled={!!busy} onClick={() => pick(c.id)}>
                {c.id ? <FolderIcon /> : <span class="project-move-none" aria-hidden="true" />}
                <span>{c.name}</span>
                {here ? <span class="project-move-here">current</span> : busy === (c.id || 'none') ? <span class="project-move-here">Moving…</span> : null}
              </button>
            </li>
          )
        })}
        {onCreate ? (
          <li key="new">
            {naming ? (
              <form class="project-move-new" onSubmit={create}>
                <input
                  type="text"
                  class="project-input"
                  aria-label="New project name"
                  placeholder="New project name"
                  maxLength={60}
                  value={name}
                  autoFocus
                  onInput={(e) => setName(e.currentTarget.value)}
                />
                <button type="submit" class="lg-pill-btn" disabled={!name.trim() || !!busy}>
                  {busy === 'new' ? 'Creating…' : 'Create and move'}
                </button>
              </form>
            ) : (
              <button type="button" class="project-move" disabled={!!busy} onClick={() => setNaming(true)}>
                <span class="project-move-none" aria-hidden="true">+</span>
                <span>New project…</span>
              </button>
            )}
          </li>
        ) : null}
      </ul>
      {error ? (
        <p class="project-error" role="alert">
          {error}
        </p>
      ) : null}
    </Sheet>,
    document.body,
  )
}

/**
 * The sheet that switches a project's lead: one of its chats (the current
 * lead marked), or a new lead chat (the New chat dialog in lead mode).
 * @param {{project: object, rows: object[], onPick: (id: string) => Promise<any>, onNewLead?: (() => void)|null, onClose: () => void}} p
 */
export function ChangeLead({ project, rows, onPick, onNewLead = null, onClose }) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const lead = currentLead(rows, project.id)
  const pick = async (id) => {
    if (busy) return
    if (id === lead?.id) return onClose()
    setBusy(id)
    setError('')
    try {
      await onPick(id)
      onClose()
    } catch (err) {
      setError(String(err?.words || err?.message || 'That did not work.'))
      setBusy('')
    }
  }
  return createPortal(
    <Sheet open onClose={onClose} title={`Lead of “${project.name}”`} detent={0.6}>
      <p class="project-hint">The lead is the project's own session: it writes the brief with you and runs the project's chats. One at a time.</p>
      <ul class="project-moves" aria-label="Chats of the project">
        {rows.map((r) => {
          const here = r.id === lead?.id
          return (
            <li key={r.id}>
              <button type="button" class="project-move" aria-current={here ? 'true' : undefined} disabled={!!busy} onClick={() => pick(r.id)}>
                <span>{r.title}</span>
                {here ? <span class="project-move-here">lead</span> : busy === r.id ? <span class="project-move-here">Switching…</span> : null}
              </button>
            </li>
          )
        })}
        {onNewLead ? (
          <li key="new">
            <button
              type="button"
              class="project-move"
              disabled={!!busy}
              onClick={() => {
                onClose()
                onNewLead()
              }}
            >
              <span class="project-move-none" aria-hidden="true">
                +
              </span>
              <span>New lead chat…</span>
            </button>
          </li>
        ) : null}
      </ul>
      {error ? (
        <p class="project-error" role="alert">
          {error}
        </p>
      ) : null}
    </Sheet>,
    document.body,
  )
}

/**
 * The sheets the sidebar opens for projects, and the actions that open them.
 * @param {{actions: object, store?: object}} p  actions.moveToProject(threadId, projectId)
 */
export function useProjectSheets(actions, store = projectsStore()) {
  const [open, setOpen] = useState(null) // {kind: 'edit', project} | {kind: 'move', row}
  const projects = useProjects(store)
  const close = () => setOpen(null)
  const sheets =
    open?.kind === 'edit' ? (
      <ProjectEditor project={open.project} projects={projects} onSave={(p) => store.save(p)} onDelete={(p) => store.remove(p.id)} onClose={close} />
    ) : open?.kind === 'lead' ? (
      <ChangeLead
        project={open.project}
        rows={open.rows}
        onPick={(id) => actions.makeLead(id)}
        onNewLead={actions.newLeadChat ? () => actions.newLeadChat(open.project.id) : null}
        onClose={close}
      />
    ) : open?.kind === 'move' ? (
      <MoveToProject row={open.row} projects={projects} onMove={(id) => actions.moveToProject?.(open.row.id, id)} onCreate={(p) => store.save(p)} onClose={close} />
    ) : null
  return {
    projects,
    sheets,
    // A project is made with its lead chat (NewThread newProject); the bare
    // sheet stays for a page without that action.
    newProject: actions.newProject ? () => actions.newProject() : () => setOpen({ kind: 'edit', project: null }),
    editProject: (project) => setOpen({ kind: 'edit', project }),
    deleteProject: (project, say = () => {}) => store.remove(project.id).catch((err) => say(String(err?.words || 'Could not delete it.'))),
    moveChat: actions.moveToProject ? (row) => setOpen({ kind: 'move', row }) : null,
    // A project's lead: the switch sheet, and a chat's own menu entries
    // (each with run; a refusal is said with say).
    changeLead: actions.makeLead ? (project, rows) => setOpen({ kind: 'lead', project, rows }) : null,
    leadItems: (row, say = () => {}) => {
      if (!actions.makeLead || !actions.setLead) return []
      const fail = (err) => say(String(err?.words || 'That did not work.'))
      return leadItems(row).map((it) => ({
        ...it,
        run: () => Promise.resolve(it.id === 'lead' ? actions.makeLead(row.id) : actions.setLead(row.id, false)).catch(fail),
      }))
    },
  }
}

/** The chat's project, as a small label by its title (ChatHeader.jsx). */
export function ProjectChip({ projectId, lead = false }) {
  const projects = useProjects()
  const text = projectChipText(projects, { projectId, projectLead: lead })
  if (!text) return null
  return (
    <span class="chat-head-project" data-lead={lead ? 'true' : undefined} title={lead ? `The lead of the project ${projectChipText(projects, { projectId })}` : `Project: ${text}`}>
      <FolderIcon />
      <span>{text}</span>
    </span>
  )
}
