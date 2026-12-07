// The usage of one account (usage.js summarize): full bars per window
// (UsageBars: the model picker's header, the Accounts panel), or one small
// meter of the tightest window (UsageMeter: beside the model pill, in the
// picker's rail). Colours: green with room, amber at 20% left or less, red
// when out (T3 Code shows the same "% left" and reset, per window).

import './usage.css'
import { usageLine } from './usage.js'

const PACE = { ahead: 'Using faster than an even pace', under: 'Using slower than an even pace', on: 'On an even pace' }

/** Full bars: one row per window. */
function External({ summary }) {
  const ext = summary.external
  if (!ext) return null
  return (
    <a class="chat-usage-external" href={ext.url} target="_blank" rel="noopener noreferrer">
      {ext.label} ↗
    </a>
  )
}

export function UsageBars({ summary, class: cls = '' }) {
  if (!summary) return null
  if (!summary.windows.length) {
    if (!summary.note && !summary.external) return null
    return (
      <p class={`chat-usage-note ${cls}`}>
        {summary.note} <External summary={summary} />
      </p>
    )
  }
  return (
    <div class={`chat-usage ${cls}`} aria-label={`Usage: ${usageLine(summary)}`}>
      {summary.windows.map((w) => (
        <div key={w.id} class={`chat-usage-row is-${w.level}`}>
          <span class="chat-usage-label">{w.label}</span>
          <span class="chat-usage-bar" aria-hidden="true">
            <span class="chat-usage-fill" style={{ width: `${w.left}%` }} />
          </span>
          <span class="chat-usage-left" title={w.pace ? PACE[w.pace] : undefined}>
            {w.left}% left{w.pace === 'ahead' ? ' ↑' : ''}
          </span>
          {w.reset ? <span class="chat-usage-reset">resets {w.reset}</span> : <span class="chat-usage-reset" />}
        </div>
      ))}
      {summary.note || summary.external || summary.checked ? (
        <p class="chat-usage-note">
          {summary.checked ? <span class="chat-usage-checked">{summary.checked}</span> : null} {summary.note} <External summary={summary} />
        </p>
      ) : null}
    </div>
  )
}

/** A small meter of the tightest window, with every window in its tooltip. */
export function UsageMeter({ summary, label = true, class: cls = '' }) {
  const h = summary?.headline
  if (!h) return null
  const line = usageLine(summary)
  return (
    <span class={`chat-usage-meter is-${h.level} ${cls}`} title={line} aria-label={`Usage: ${line}`} role="img">
      <span class="chat-usage-meter-bar" aria-hidden="true">
        <span class="chat-usage-fill" style={{ width: `${h.left}%` }} />
      </span>
      {label ? <span class="chat-usage-meter-text">{h.left}%</span> : null}
    </span>
  )
}
