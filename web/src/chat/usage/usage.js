// Usage limits of the accounts the agents run on, as the hub reports them
// (internal/usage; hello capabilities.usage and the "usage" frame), shaped
// for the page the way T3 Code shows them: per window "X% left", when it
// resets, and whether the account is running low. Pure, tested in Node.

/** The hub's key of the account an instance or a thread runs on. */
export function usageKey({ account = '', driver = '' } = {}, machine = '') {
  if (typeof account === 'string' && account.startsWith('hub:')) return account
  if (!machine || !driver) return ''
  return `machine:${machine}:${driver}`
}

/** The limits of one account from the usage map, or null. */
export function limitsFor(usage, key) {
  if (!usage || typeof usage !== 'object' || !key) return null
  const l = usage[key]
  return l && typeof l === 'object' && Array.isArray(l.windows) ? l : null
}

const LOW = 20 // % left at or under which an account is running low

/** How a share left reads: 'ok', 'low' or 'out'. */
export function levelOf(left) {
  if (left <= 0) return 'out'
  if (left <= LOW) return 'low'
  return 'ok'
}

const pad = (n) => String(n).padStart(2, '0')
const DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']

/** When a window resets, briefly: "in 42m", "in 3h 5m", "Fri 14:00". */
export function resetText(resetsAt, now = Date.now()) {
  if (!resetsAt || !Number.isFinite(resetsAt)) return ''
  const ms = resetsAt - now
  if (ms <= 0) return 'resetting now'
  const mins = Math.ceil(ms / 60000)
  if (mins < 60) return `in ${mins}m`
  if (mins < 24 * 60) {
    const h = Math.floor(mins / 60)
    const m = mins % 60
    return m ? `in ${h}h ${m}m` : `in ${h}h`
  }
  const d = new Date(resetsAt)
  return `${DAYS[d.getDay()]} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

const STALE = 20 * 60000 // older than this, a reading says when it was made

/** "checked 14:05" (or "checked Fri 14:05") for a reading over 20 minutes old; '' otherwise. */
export function checkedText(checkedAt, now = Date.now()) {
  if (!checkedAt || !Number.isFinite(checkedAt) || now - checkedAt < STALE) return ''
  const d = new Date(checkedAt)
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  return now - checkedAt < 24 * 3600000 ? `checked ${hm}` : `checked ${DAYS[d.getDay()]} ${hm}`
}

/**
 * Where usage stands in a window against an even pace (T3 Code): 'ahead'
 * when more is used than time has passed (by over 5 points), 'under' when
 * less, else 'on'. '' when the window's length or reset is unknown.
 */
export function paceOf(w, now = Date.now()) {
  if (!w.windowMins || !w.resetsAt) return ''
  const total = w.windowMins * 60000
  const elapsed = Math.min(Math.max(total - (w.resetsAt - now), 0), total)
  const elapsedPct = (elapsed / total) * 100
  const d = w.usedPercent - elapsedPct
  if (d > 5) return 'ahead'
  if (d < -5) return 'under'
  return 'on'
}

/**
 * The windows to show, each {id, label, left, level, reset, pace}, and the
 * headline: the tightest of them (the least left), which is what decides
 * whether the account can be used now.
 */
export function summarize(limits, now = Date.now()) {
  if (!limits) return null
  const windows = limits.windows
    .filter((w) => w && Number.isFinite(w.usedPercent))
    .map((w) => {
      const left = Math.max(0, Math.min(100, Math.round(100 - w.usedPercent)))
      return { id: w.id, kind: w.kind, label: w.label || w.id, left, level: levelOf(left), reset: resetText(w.resetsAt, now), pace: paceOf(w, now) }
    })
  let headline = null
  for (const w of windows) if (!headline || w.left < headline.left) headline = w
  const note = limits.unavailable
    ? limits.unavailable.message ||
      (limits.unavailable.reason === 'unsupported' ? 'Usage is not reported for this provider' : 'Could not read usage')
    : ''
  // Where the provider shows the usage itself (an https link only).
  const ext = limits.external
  const external =
    ext && typeof ext.url === 'string' && ext.url.startsWith('https://') ? { label: String(ext.label || 'Usage'), url: ext.url } : null
  return { windows, headline, note, external, plan: limits.plan || '', checkedAt: limits.checkedAt || 0, checked: checkedText(limits.checkedAt, now) }
}

/** One line for a tooltip or a screen reader: "Session 62% left (in 2h) · Weekly 40% left (Fri 14:00)". */
export function usageLine(summary) {
  if (!summary) return ''
  const parts = summary.windows.map((w) => `${w.label} ${w.left}% left${w.reset ? ` (resets ${w.reset})` : ''}`)
  if (!parts.length && summary.note) return summary.note
  return parts.join(' · ') + (parts.length && summary.checked ? ` · ${summary.checked}` : '')
}

/**
 * Why an account shows no usage: one that needs a new sign-in; a provider
 * signed in on the machine itself, whose quota Papaya cannot read (an
 * account added under Settings > Accounts can show it); or none read yet.
 */
export function noUsageWhy(inst, machine) {
  if (inst?.ready === false) return 'This account needs a new sign-in (Settings → Accounts); its usage shows once it is signed in again.'
  if (!usageKey(inst ?? {}, machine).startsWith('hub:')) return "This is signed in on the machine itself, so Papaya can't read its usage. Add the account under Settings → Accounts to see it here."
  return 'Usage not read yet.'
}
