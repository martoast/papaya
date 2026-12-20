// A message answered by its own model (Alex, 2026-12-19: "the Papaya
// session is its own chat, and you add whatever model you want"). The
// composer's picker changes the chat's default ("From now on", thread.set);
// with "This message only" on, a pick is kept here instead and sent with the
// next message as message.send's driver, then cleared. The hub answers it
// with that agent and model and goes back to the default after.

/** The driver a pick makes, relative to the chat: only what differs. */
export function driverFor(thread, pick) {
  const curAgent = thread?.homeAgent || thread?.agent || 'claude'
  const d = {}
  const agent = pick?.agent || curAgent
  if (agent !== curAgent) d.agent = agent
  const curAccount = thread?.homeAgent ? thread?.homeAccount || '' : thread?.account || ''
  const account = pick?.account || ''
  if (agent !== curAgent || account !== curAccount) d.account = account || 'machine'
  if (pick?.model) d.model = pick.model
  if (pick?.effort) d.effort = pick.effort
  return Object.keys(d).length ? d : null
}

const KIND = { claude: 'Claude', codex: 'Codex', gemini: 'Gemini' }

/** "Codex · gpt-6", "Claude · opus · high": the chip's words. */
export function driverLabel(thread, d) {
  if (!d) return ''
  const agent = d.agent || thread?.homeAgent || thread?.agent || 'claude'
  const parts = [KIND[agent] || agent]
  if (d.model) parts.push(d.model)
  if (d.effort) parts.push(d.effort)
  return parts.join(' · ')
}

/**
 * The quiet divider under a run whose engine differs from the run before
 * it: only the parts that changed ("Claude opus → Codex gpt-6"). null when
 * nothing changed or either run has no stamp.
 */
export function engineChange(prev, run) {
  if (!prev?.agent || !run?.agent) return null
  const same = prev.agent === run.agent && (prev.model || '') === (run.model || '') && (prev.effort || '') === (run.effort || '')
  if (same) return null
  const name = (r) => [KIND[r.agent] || r.agent, r.model || 'default', r.effort].filter(Boolean).join(' ')
  if (prev.agent === run.agent) {
    const a = [prev.model || 'default', prev.effort].filter(Boolean).join(' ')
    const b = [run.model || 'default', run.effort].filter(Boolean).join(' ')
    return `${KIND[run.agent] || run.agent} ${a} → ${b}`
  }
  return `${name(prev)} → ${name(run)}`
}
