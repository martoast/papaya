// The chat's goal (hub thread.goal), on one line between the conversation and
// the composer: what it is, its state and the time against its budget. Open
// it for the done criteria, who set it, the hub's note and the buttons; edit
// it in place (desktop) or in a sheet (phone). The words and the thread.set
// bodies come from goal.js.

import './goal.css'
import { useEffect, useReducer, useRef, useState } from 'preact/hooks'
import { createPortal } from 'preact/compat'
import { Sheet } from '../sheet/Sheet.jsx'
import {
  BUDGETS,
  DONE_MAX,
  GOAL_MAX,
  budgetOf,
  budgetText,
  goalAction,
  goalCommand,
  goalEdit,
  goalOf,
  setByText,
  stateWord,
  validateGoal,
} from './goal.js'

function TargetIcon() {
  return (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <circle cx="8" cy="8" r="6.25" />
      <circle cx="8" cy="8" r="3.5" />
      <circle cx="8" cy="8" r="0.9" fill="currentColor" stroke="none" />
    </svg>
  )
}

function useTick(ms, on) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => {
    if (!on) return
    const t = setInterval(bump, ms)
    return () => clearInterval(t)
  }, [ms, on])
}

const failure = (err) => err?.ack?.error || err?.message || err?.code || 'unknown'

/**
 * The editor's fields: Goal, Done when, Budget; Save and Cancel.
 * @param {{goal: object|null, onSave: (value: object) => Promise<void>, onCancel: () => void, autoFocus?: boolean}} p
 */
export function GoalEditor({ goal, onSave, onCancel, autoFocus = true }) {
  const fresh = !goal || goal.state === 'met'
  const [text, setText] = useState(fresh ? '' : goal.text)
  const [done, setDone] = useState(fresh ? '' : goal.done || '')
  const [budget, setBudget] = useState(fresh ? 0 : budgetOf(goal))
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const first = useRef(null)
  const live = useRef(true)
  useEffect(() => () => (live.current = false), [])
  useEffect(() => {
    if (autoFocus) first.current?.focus({ preventScroll: true })
  }, [])

  const submit = (e) => {
    e.preventDefault()
    if (busy) return
    const v = validateGoal({ text, done, budgetMin: budget })
    if (!v.ok) {
      setError(v.error)
      return
    }
    setError('')
    setBusy(true)
    onSave(v.value).then(
      () => {
        if (live.current) setBusy(false)
      },
      (err) => {
        if (!live.current) return
        setBusy(false)
        setError(`Could not save the goal: ${failure(err)}`)
      },
    )
  }

  return (
    <form
      class="chat-goal-form"
      onSubmit={submit}
      onKeyDown={(e) => {
        if (e.key === 'Escape') {
          e.preventDefault()
          e.stopPropagation()
          onCancel()
        }
      }}
    >
      <label class="chat-goal-field">
        <span class="chat-goal-label">Goal</span>
        <input
          ref={first}
          class="chat-goal-input"
          type="text"
          value={text}
          maxLength={GOAL_MAX}
          placeholder="What this chat should get done"
          onInput={(e) => {
            setText(e.currentTarget.value)
            setError('')
          }}
        />
      </label>
      <label class="chat-goal-field">
        <span class="chat-goal-label">
          Done when <span class="chat-goal-optional">(optional)</span>
        </span>
        <textarea
          class="chat-goal-input chat-goal-textarea"
          rows={2}
          value={done}
          maxLength={DONE_MAX}
          placeholder="How you and the agent will know it is done"
          onInput={(e) => {
            setDone(e.currentTarget.value)
            setError('')
          }}
        />
      </label>
      <label class="chat-goal-field">
        <span class="chat-goal-label">Budget</span>
        <select class="chat-goal-input chat-goal-select" value={String(budget)} onChange={(e) => setBudget(Number(e.currentTarget.value))}>
          {BUDGETS.map(([m, label]) => (
            <option key={m} value={String(m)}>
              {label}
            </option>
          ))}
        </select>
      </label>
      {error ? (
        <p class="chat-goal-error" role="alert">
          {error}
        </p>
      ) : null}
      <div class="chat-goal-actions">
        <button type="submit" class="chat-btn chat-goal-save" disabled={busy}>
          {busy ? 'Saving…' : 'Save'}
        </button>
        <button type="button" class="chat-btn" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  )
}

/**
 * @param {{thread: object, socket?: {send: (cmd: object) => Promise<unknown>}|null,
 *   editing?: boolean, onEditing?: (on: boolean) => void, phone?: boolean}} props
 *   editing: the editor is open (the header menu's "Set a goal" opens it too).
 */
export function GoalBar({ thread, socket = null, editing = false, onEditing = () => {}, phone = false }) {
  const goal = goalOf(thread)
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const live = useRef(true)
  useEffect(() => () => (live.current = false), [])
  useTick(30_000, Boolean(goal && goal.state === 'active' && budgetOf(goal)))

  const send = (change) => socket.send(goalCommand(thread.id, change))
  const act = (change) => {
    if (!socket || busy) return
    setBusy(true)
    setError('')
    send(change).then(
      () => {
        if (!live.current) return
        setBusy(false)
        if (change.clear) setOpen(false)
      },
      (err) => {
        if (!live.current) return
        setBusy(false)
        setError(`Could not change the goal: ${failure(err)}`)
      },
    )
  }
  const save = (value) => {
    const change = goalEdit(goal, value)
    if (!change) {
      onEditing(false)
      return Promise.resolve()
    }
    return send(change).then(() => {
      if (live.current) onEditing(false)
    })
  }

  if (!goal && !editing) return null

  const editor = editing ? <GoalEditor key={goal?.setAt ?? 'new'} goal={goal} onSave={save} onCancel={() => onEditing(false)} /> : null

  // A phone edits in a sheet (as the chat settings); the bar stays as it was.
  const sheet =
    editor && phone
      ? createPortal(
          <Sheet open onClose={() => onEditing(false)} title={!goal || goal.state === 'met' ? 'Set a goal' : 'Edit goal'} detent={0.7}>
            <div class="chat-goal-sheet">{editor}</div>
          </Sheet>,
          document.body,
        )
      : null

  if (!goal) {
    // No goal yet: the editor alone (desktop) or only the sheet (phone).
    if (phone) return sheet
    return (
      <section class="chat-goal" role="region" aria-label="Goal" data-open="true">
        <h3 class="chat-goal-heading">
          <span class="chat-goal-icon">
            <TargetIcon />
          </span>
          Set a goal
        </h3>
        {editor}
      </section>
    )
  }

  const time = budgetText(goal)
  const by = setByText(goal)
  const met = goal.state === 'met'
  const expanded = open || (editing && !phone)
  return (
    <section class="chat-goal" role="region" aria-label="Goal" data-state={goal.state} data-open={expanded ? 'true' : undefined}>
      <div class="chat-goal-line">
        <button
          type="button"
          class="chat-goal-toggle"
          aria-expanded={expanded ? 'true' : 'false'}
          onClick={() => setOpen((o) => !o)}
          title={expanded ? 'Hide the goal' : `Goal: ${goal.text}`}
        >
          <span class="chat-goal-icon">
            <TargetIcon />
          </span>
          <span class="chat-goal-text">{goal.text}</span>
          <span class="chat-goal-chip" data-state={goal.state}>
            {stateWord(goal.state)}
          </span>
          {time ? (
            <span class="chat-goal-time" data-over={time.over ? 'true' : undefined} title={time.over ? 'Over budget' : 'Time against the budget'}>
              {time.text}
              {time.over ? <span class="chat-sr"> (over budget)</span> : null}
            </span>
          ) : null}
        </button>
        {met && socket && !expanded ? (
          <button type="button" class="chat-goal-btn" disabled={busy} aria-label="Clear the goal" onClick={() => act(goalAction.clear())}>
            Clear
          </button>
        ) : null}
      </div>
      {expanded && editing && !phone ? (
        <div class="chat-goal-panel">{editor}</div>
      ) : expanded ? (
        <div class="chat-goal-panel">
          {goal.done ? (
            <p class="chat-goal-detail">
              <span class="chat-goal-key">Done when:</span> {goal.done}
            </p>
          ) : null}
          {goal.note ? <p class="chat-goal-detail chat-goal-note">{goal.note}</p> : null}
          {by ? <p class="chat-goal-detail chat-goal-by">{by}</p> : null}
          {error ? (
            <p class="chat-goal-error" role="alert">
              {error}
            </p>
          ) : null}
          {socket ? (
            <div class="chat-goal-actions">
              {goal.state === 'active' ? (
                <button type="button" class="chat-goal-btn" disabled={busy} onClick={() => act(goalAction.pause())}>
                  Pause
                </button>
              ) : null}
              {goal.state === 'paused' ? (
                <button type="button" class="chat-goal-btn" disabled={busy} onClick={() => act(goalAction.resume())}>
                  Resume
                </button>
              ) : null}
              {!met ? (
                <button type="button" class="chat-goal-btn" disabled={busy} onClick={() => onEditing(true)}>
                  Edit
                </button>
              ) : null}
              {!met ? (
                <button type="button" class="chat-goal-btn" disabled={busy} onClick={() => act(goalAction.met())}>
                  Mark met
                </button>
              ) : null}
              <button type="button" class="chat-goal-btn" disabled={busy} aria-label="Clear the goal" onClick={() => act(goalAction.clear())}>
                Clear
              </button>
            </div>
          ) : null}
        </div>
      ) : null}
      {error && !expanded ? (
        <p class="chat-goal-error" role="alert">
          {error}
        </p>
      ) : null}
      {sheet}
    </section>
  )
}
