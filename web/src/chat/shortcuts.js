// Shortcuts are data (14.6): one table of key, command and when it applies.
// Key handling and every label (tooltips, later the palette) read it, so a
// label can never disagree with what the key does.

/**
 * @typedef {object} Binding
 * @property {string} command
 * @property {string} key    "Mod" is ⌘ on a Mac and Ctrl elsewhere
 * @property {string} when   where it applies, in words
 */

/** @type {Binding[]} */
export const BINDINGS = [
  { command: 'send', key: 'Enter', when: 'in the composer (a desktop keyboard)' },
  { command: 'newline', key: 'Shift+Enter', when: 'in the composer' },
  { command: 'recall', key: 'ArrowUp', when: 'in an empty composer' },
  { command: 'stop', key: 'Mod+.', when: 'while the agent works' },
  { command: 'allow', key: 'Enter', when: 'an approval or plan is waiting and the composer is empty' },
  { command: 'deny', key: 'Escape', when: 'an approval is waiting and the composer is empty' },
  { command: 'model', key: 'Mod+Shift+M', when: 'in a chat' },
]

export const isMac = (platform = globalThis.navigator?.platform ?? '') => /Mac|iPhone|iPad/.test(platform)

const MAC = { Mod: '⌘', Shift: '⇧', Alt: '⌥', Enter: '↩', ArrowUp: '↑', Escape: 'Esc' }
const OTHER = { Mod: 'Ctrl', Enter: 'Enter', ArrowUp: '↑', Escape: 'Esc' }

/** "⌘." on a Mac, "Ctrl+." elsewhere. */
export function keyLabel(key, mac = isMac()) {
  const parts = key.split('+')
  if (mac) return parts.map((p) => MAC[p] ?? p).join('')
  return parts.map((p) => OTHER[p] ?? p).join('+')
}

/** The label of a command's key, or '' when it has none. */
export function shortcutLabel(command, mac = isMac()) {
  const b = BINDINGS.find((x) => x.command === command)
  return b ? keyLabel(b.key, mac) : ''
}

/** Whether a keydown is the command's key. */
export function matches(event, command, mac = isMac()) {
  const b = BINDINGS.find((x) => x.command === command)
  if (!b) return false
  const parts = b.key.split('+')
  const key = parts[parts.length - 1]
  const want = new Set(parts.slice(0, -1))
  const mod = mac ? event.metaKey : event.ctrlKey
  if (want.has('Mod') !== Boolean(mod)) return false
  if (want.has('Shift') !== Boolean(event.shiftKey)) return false
  if (want.has('Alt') !== Boolean(event.altKey)) return false
  if (!want.has('Mod') && (event.metaKey || event.ctrlKey)) return false
  return event.key === key || event.key.toLowerCase() === key.toLowerCase()
}
