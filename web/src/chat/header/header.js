// Pure helpers for the chat header (T3 layout).

/**
 * Displayable machine name from a thread's machine field.
 * Verified identity keys (node:..., ssh:...) are internal handles, not names.
 */
export function displayMachine(machine) {
  if (!machine) return ''
  const s = String(machine).trim()
  if (!s || s.startsWith('node:') || s.startsWith('ssh:')) return ''
  return s
}

/**
 * Two-character uppercase monogram for the machine badge (e.g. "harbor-api" -> "HA",
 * "devbox" -> "DE"), matching T3's compact square badge beside the breadcrumb.
 */
export function machineMonogram(name) {
  const s = displayMachine(name)
  if (!s) return ''
  const parts = s.split(/[-_.\s]+/).filter(Boolean)
  if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase()
  return s.slice(0, 2).toUpperCase()
}

/**
 * Shortens a remote absolute path for header display while preserving the full
 * path for tooltips: /home/<user>/foo -> ~/foo, /Users/<user>/foo -> ~/foo.
 */
export function shortFolder(cwd) {
  if (!cwd) return ''
  const s = String(cwd).trim()
  if (!s) return ''
  const m = s.match(/^\/(?:home|Users)\/[^/]+(\/.*)?$/)
  if (m) return m[1] ? `~${m[1]}` : '~'
  return s
}

/**
 * The phone header's subtitle, as T3's "‹project› · ‹machine›" (18-mobile
 * 18.4): the folder's last part (home is "~"), then the machine's name.
 */
export function phoneSubtitle(machine, cwd) {
  const m = displayMachine(machine)
  const short = shortFolder(cwd)
  const f = !short || short === '~' ? short : short.split('/').filter(Boolean).pop() || short
  if (m && f) return `${f} · ${m}`
  return m || f || ''
}

/** Default overflow menu items (Voice, Full screen, Settings, Devices). */
export const DEFAULT_OVERFLOW_IDS = Object.freeze(['voice', 'fullscreen', 'settings', 'devices'])

export function defaultOverflowItems(handlers = {}) {
  return [
    { id: 'voice', label: 'Voice', onSelect: handlers.onVoice ?? null },
    { id: 'fullscreen', label: 'Full screen', onSelect: handlers.onFullscreen ?? null },
    { id: 'settings', label: 'Settings', onSelect: handlers.onSettings ?? null },
    { id: 'devices', label: 'Devices', onSelect: handlers.onDevices ?? null },
  ]
}
