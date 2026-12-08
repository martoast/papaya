// writeClipboard puts text on the system clipboard, by whichever route the
// browser permits. Kept free of xterm imports so pages that never open a
// terminal do not pull in the terminal bundle just to copy text.
export async function writeClipboard(text) {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    // The async API needs a recent user gesture in some browsers, and OSC 52
    // arrives from the network a turn later than the keystroke that caused it.
    // The old synchronous path has no such requirement.
    return legacyCopy(text)
  }
}

function legacyCopy(text) {
  const ta = document.createElement('textarea')
  ta.value = text
  ta.setAttribute('readonly', '')
  ta.style.cssText = 'position:fixed;top:-9999px;opacity:0'
  document.body.appendChild(ta)

  // Selecting the textarea steals focus; the terminal must get it back or the
  // next keystroke goes nowhere.
  const focused = document.activeElement
  ta.select()
  let ok = false
  try {
    ok = document.execCommand('copy')
  } catch {
    ok = false
  }
  ta.remove()
  focused?.focus?.()
  return ok
}
