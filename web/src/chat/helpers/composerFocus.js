// Typing anywhere lands in the composer (docs/chat/14-interface-feel.md 14.6,
// as amended by 12 "Type-to-focus"): a printable key, or a paste, made while
// nothing else has a claim on it goes to the end of the active chat's
// composer. Something has a claim when a control has focus (so Space and
// Enter act on that control), when the key is inside a terminal, a dialog or
// an editor, when a modifier makes it a shortcut, while text composition (an
// IME) is in progress, and while a pointer is held (a selection being
// extended).

// Elements that own the keys typed in them.
const CLAIMS = [
  'input',
  'textarea',
  'select',
  'button',
  'a[href]',
  '[contenteditable=""]',
  '[contenteditable="true"]',
  '.xterm',
  'dialog',
  '[role="dialog"]',
  '[role="alertdialog"]',
  '[aria-modal="true"]',
  '[data-modal]',
  '[data-editor]',
].join(', ')

// A modal open anywhere takes the keyboard, wherever focus is.
const OPEN_MODAL = 'dialog[open], [aria-modal="true"], [data-modal]'

// An element that may hold focus without claiming keys (the timeline's
// scroll container) carries this attribute.
const PASSTHROUGH = 'data-type-to-composer'

/**
 * Reports whether a key event is one printable character (a letter, a digit,
 * a space, a symbol, one emoji) rather than a named key.
 * @param {{key?: string}} event
 * @returns {boolean}
 */
export function isPrintableKey(event) {
  return typeof event.key === 'string' && [...event.key].length === 1
}

/**
 * Reports whether something other than the composer has a claim on input
 * aimed at `target`: a focused control, or a terminal, dialog or editor.
 * @param {Document} doc
 * @param {Element|null} target
 * @returns {boolean}
 */
export function hasClaim(doc, target) {
  const active = doc.activeElement
  if (active && active !== doc.body && active !== doc.documentElement && !active.hasAttribute?.(PASSTHROUGH)) {
    return true
  }
  if (target && target !== active && target.closest?.(CLAIMS)) return true
  return Boolean(doc.querySelector?.(OPEN_MODAL))
}

function usable(composer) {
  return Boolean(composer) && composer.isConnected !== false && !composer.disabled && !composer.readOnly
}

/**
 * Reports whether a keydown should be forwarded to the composer.
 * @param {KeyboardEvent} event
 * @param {{doc: Document, composer: HTMLTextAreaElement|null, pointerHeld?: boolean}} context
 * @returns {boolean}
 */
export function shouldForwardKey(event, { doc, composer, pointerHeld = false }) {
  if (event.defaultPrevented || event.isComposing || event.keyCode === 229) return false
  if (event.ctrlKey || event.metaKey || event.altKey) return false
  if (!isPrintableKey(event) || pointerHeld || !usable(composer)) return false
  return !hasClaim(doc, event.target)
}

/**
 * Puts text at the end of the composer, focuses it with the caret after the
 * text, and fires an input event so the composer's own handlers see it.
 * @param {HTMLTextAreaElement} composer
 * @param {string} text
 */
export function insertAtEnd(composer, text) {
  composer.focus({ preventScroll: true })
  const end = composer.value.length
  if (typeof composer.setRangeText === 'function') composer.setRangeText(text, end, end, 'end')
  else composer.value += text
  composer.dispatchEvent(new Event('input', { bubbles: true }))
}

/**
 * Starts forwarding stray keys and pastes to a composer.
 * @param {object} options
 * @param {() => HTMLTextAreaElement|null} options.getComposer  The active chat's composer, read on each key.
 * @param {() => boolean} [options.isActive]  False while this chat is not the one in use.
 * @param {Document} [options.doc]
 * @returns {() => void} stop
 */
export function installComposerFocus({ getComposer, isActive = () => true, doc = globalThis.document }) {
  let pointerHeld = false
  const down = () => (pointerHeld = true)
  const up = () => (pointerHeld = false)

  const onKey = (event) => {
    if (!isActive()) return
    const composer = getComposer()
    if (!shouldForwardKey(event, { doc, composer, pointerHeld })) return
    event.preventDefault()
    insertAtEnd(composer, event.key)
  }

  const onPaste = (event) => {
    if (event.defaultPrevented || !isActive() || pointerHeld) return
    const composer = getComposer()
    if (!usable(composer) || hasClaim(doc, event.target)) return
    const text = event.clipboardData?.getData('text/plain')
    if (!text) return
    event.preventDefault()
    insertAtEnd(composer, text)
  }

  doc.addEventListener('keydown', onKey)
  doc.addEventListener('paste', onPaste)
  doc.addEventListener('pointerdown', down, true)
  doc.addEventListener('pointerup', up, true)
  doc.addEventListener('pointercancel', up, true)

  return () => {
    doc.removeEventListener('keydown', onKey)
    doc.removeEventListener('paste', onPaste)
    doc.removeEventListener('pointerdown', down, true)
    doc.removeEventListener('pointerup', up, true)
    doc.removeEventListener('pointercancel', up, true)
  }
}
