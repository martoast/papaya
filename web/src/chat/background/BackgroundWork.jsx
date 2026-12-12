// The line above the composer that shows what the agent has running in the
// background (T3 Code's "Now" line): one summary with a running clock; open
// it for each task, its command and, for a subagent, its latest step.

import { useEffect, useReducer, useRef, useState } from 'preact/hooks'
import { backgroundOf, backgroundSummary, since, swarmAgents, taskLabel, taskVerb } from './background.js'

/** How long a stop the hub accepted may take before the button comes back. */
const STOP_WAIT_MS = 15_000

function useTick(ms, on) {
  const [, bump] = useReducer((n) => n + 1, 0)
  useEffect(() => {
    if (!on) return
    const t = setInterval(bump, ms)
    return () => clearInterval(t)
  }, [ms, on])
}

const ICON = {
  command: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <rect x="1.5" y="2.5" width="13" height="11" rx="2" />
      <path d="M4.5 6.5l2 1.5-2 1.5M8.5 10h3" />
    </svg>
  ),
  monitor: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <path d="M1.5 8s2.5-4.5 6.5-4.5S14.5 8 14.5 8 12 12.5 8 12.5 1.5 8 1.5 8z" />
      <circle cx="8" cy="8" r="2" />
    </svg>
  ),
  subagent: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" stroke-dasharray="2 2" aria-hidden="true">
      <circle cx="8" cy="8" r="6" />
    </svg>
  ),
  workflow: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true">
      <circle cx="4" cy="5" r="2" />
      <circle cx="12" cy="5" r="2" />
      <circle cx="8" cy="12" r="2" />
      <path d="M5.5 6.5 7 10.5M10.5 6.5 9 10.5" />
    </svg>
  ),
}

/**
 * @param {{thread: object, socket?: {send: (cmd: object) => Promise<unknown>}}} props
 */
export function BackgroundWork({ thread, socket = null }) {
  const tasks = backgroundOf(thread)
  const [open, setOpen] = useState(false)
  // taskId -> 'stopping' | an error's words; a task leaves the list when the
  // agent reports it ended.
  const [stops, setStops] = useState({})
  // Each press is an attempt; a late answer to an earlier one (the same task
  // id reused) changes nothing.
  const attempts = useRef({})
  const counter = useRef(0) // one count for the whole line: a returning task id never reuses an attempt
  const stop = (id) => {
    if (!socket || stops[id] === 'stopping') return
    const n = ++counter.current
    attempts.current[id] = n
    const mine = () => attempts.current[id] === n
    setStops((s) => ({ ...s, [id]: 'stopping' }))
    socket
      .send({ type: 'task.stop', threadId: thread.id, taskId: id })
      .then(() => {
        // Accepted: the task leaves the list when the agent reports it
        // ended. One the agent (or the hub's check) turned down stays: after
        // a while the button comes back, to try again (Sol on f05ee6d).
        setTimeout(() => {
          if (mine()) setStops((s) => (s[id] === 'stopping' ? { ...s, [id]: 'It has not stopped yet. Try again.' } : s))
        }, STOP_WAIT_MS)
      })
      .catch((err) => {
        if (mine()) setStops((s) => ({ ...s, [id]: `Could not stop: ${err?.ack?.error || err?.message || err?.code || 'unknown'}` }))
      })
  }
  // A task that left the list takes its pending stop with it.
  const ids = tasks.map((t) => t.id).join(' ')
  useEffect(() => {
    const listed = new Set(ids.split(' '))
    for (const id of Object.keys(attempts.current)) if (!listed.has(id)) delete attempts.current[id]
    setStops((s) => (Object.keys(s).some((id) => !listed.has(id)) ? Object.fromEntries(Object.entries(s).filter(([id]) => listed.has(id))) : s))
  }, [ids])
  useTick(1000, tasks.length > 0)
  if (!tasks.length) return null
  const now = Date.now()
  const one = tasks.length === 1 ? tasks[0] : null
  const kind = tasks.every((t) => t.kind === tasks[0].kind) ? tasks[0].kind : tasks.some((t) => t.kind === 'workflow') ? 'workflow' : 'subagent'
  return (
    <div class="chat-bg" data-open={open ? 'true' : undefined}>
      <button type="button" class="chat-bg-line" aria-expanded={open ? 'true' : 'false'} onClick={() => setOpen((o) => !o)} title={open ? 'Hide' : 'Show what runs in the background'}>
        <span class="chat-bg-icon" data-kind={kind}>
          {ICON[kind] ?? ICON.command}
        </span>
        <span class="chat-bg-text">{backgroundSummary(tasks)}</span>
        {one && one.kind === 'subagent' && one.progress ? <span class="chat-bg-step">· {one.progress}</span> : null}
        {one && one.kind === 'workflow' && swarmAgents(one) ? <span class="chat-bg-step">· {swarmAgents(one)}</span> : null}
        {one ? <span class="chat-bg-time">{since(one.startedAt, now)}</span> : null}
      </button>
      {open ? (
        <ul class="chat-bg-list">
          {tasks.map((t) => (
            <li key={t.id} class="chat-bg-task" data-kind={t.kind}>
              <span class="chat-bg-task-head">
                <span class="chat-bg-icon" data-kind={t.kind}>
                  {ICON[t.kind] ?? ICON.command}
                </span>
                <span class="chat-bg-verb">{taskVerb(t)}</span>
                <span class="chat-bg-task-label">{taskLabel(t)}</span>
                <span class="chat-bg-time">{since(t.startedAt, now)}</span>
                {socket ? (
                  <button
                    type="button"
                    class="chat-bg-stop"
                    disabled={stops[t.id] === 'stopping'}
                    aria-label={`Stop ${taskLabel(t)}`}
                    onClick={() => stop(t.id)}
                  >
                    {stops[t.id] === 'stopping' ? 'Stopping…' : 'Stop'}
                  </button>
                ) : null}
              </span>
              {stops[t.id] && stops[t.id] !== 'stopping' ? (
                <span class="chat-bg-error" role="alert">
                  {stops[t.id]}
                </span>
              ) : null}
              {t.command && t.command !== taskLabel(t) ? <code class="chat-bg-cmd">{t.command}</code> : null}
              {t.kind === 'workflow' && (swarmAgents(t) || t.progress) ? (
                <span class="chat-bg-progress">
                  {[swarmAgents(t), t.progress ? `latest: ${t.progress}` : ''].filter(Boolean).join(' · ')}
                </span>
              ) : null}
              {t.kind === 'subagent' && (t.progress || t.toolUses) ? (
                <span class="chat-bg-progress">
                  {t.progress || ''}
                  {t.toolUses ? ` · ${t.toolUses} tool ${t.toolUses === 1 ? 'call' : 'calls'}` : ''}
                </span>
              ) : null}
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  )
}
