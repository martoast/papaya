import { test } from 'node:test'
import assert from 'node:assert/strict'
import { installComposerFocus, shouldForwardKey, isPrintableKey, hasClaim, insertAtEnd } from './composerFocus.js'

// Minimal DOM stand-ins: an element answers closest() from a set of claims it
// is inside of, and the document knows its active element.
function fakeElement({ inside = false, passthrough = false } = {}) {
  return {
    closest: () => (inside ? {} : null),
    hasAttribute: (name) => passthrough && name === 'data-type-to-composer',
  }
}

class FakeComposer extends EventTarget {
  constructor() {
    super()
    this.value = ''
    this.isConnected = true
    this.disabled = false
    this.readOnly = false
    this.focused = false
    this.inputs = 0
    this.addEventListener('input', () => this.inputs++)
  }
  focus() {
    this.focused = true
  }
  setRangeText(text, start, end) {
    this.value = this.value.slice(0, start) + text + this.value.slice(end)
  }
}

function fakeDoc() {
  const doc = new EventTarget()
  doc.body = fakeElement()
  doc.documentElement = fakeElement()
  doc.activeElement = doc.body
  doc.modalOpen = false
  doc.querySelector = () => (doc.modalOpen ? {} : null)
  return doc
}

// Event.target is a read-only getter; an own property stands in for it.
function key(k, { target = null, ...extra } = {}) {
  const e = new Event('keydown', { cancelable: true })
  Object.defineProperty(e, 'target', { value: target })
  return Object.assign(e, { key: k, ctrlKey: false, metaKey: false, altKey: false, isComposing: false, keyCode: 0, ...extra })
}

function paste(text) {
  const e = new Event('paste', { cancelable: true })
  Object.defineProperty(e, 'target', { value: null })
  return Object.assign(e, { clipboardData: { getData: (t) => (t === 'text/plain' ? text : '') } })
}

function setup() {
  const doc = fakeDoc()
  const composer = new FakeComposer()
  let active = true
  const stop = installComposerFocus({ doc, getComposer: () => composer, isActive: () => active })
  const press = (k, extra) => {
    const e = key(k, { target: doc.body, ...extra })
    doc.dispatchEvent(e)
    return e
  }
  return { doc, composer, stop, press, setActive: (v) => (active = v) }
}

test('isPrintableKey: one character, including space and an emoji; not named keys', () => {
  for (const k of ['a', 'Z', '7', ' ', '?', 'é', '😀']) assert.equal(isPrintableKey({ key: k }), true, k)
  for (const k of ['Enter', 'Tab', 'ArrowUp', 'Escape', 'Shift', 'F2', 'Dead', '', undefined]) {
    assert.equal(isPrintableKey({ key: k }), false, String(k))
  }
})

test('a printable key with nothing focused goes to the end of the composer', () => {
  const { composer, press } = setup()
  composer.value = 'hello '
  const e = press('w')
  assert.equal(composer.value, 'hello w')
  assert.equal(composer.focused, true)
  assert.equal(composer.inputs, 1, 'the composer hears an input event')
  assert.equal(e.defaultPrevented, true)
})

test('a key aimed at a focused control is left to that control (Space and Enter included)', () => {
  const { doc, composer, press } = setup()
  doc.activeElement = fakeElement() // a focused button, link or field
  for (const k of [' ', 'Enter', 'a']) {
    const e = press(k, { target: doc.activeElement })
    assert.equal(e.defaultPrevented, false, k)
  }
  assert.equal(composer.value, '')
})

test('the timeline container may hold focus without claiming keys', () => {
  const { doc, composer, press } = setup()
  doc.activeElement = fakeElement({ passthrough: true })
  press('x', { target: doc.activeElement })
  assert.equal(composer.value, 'x')
})

test('keys inside a terminal, dialog or editor are left alone', () => {
  const { doc, composer } = setup()
  const e = key('a', { target: fakeElement({ inside: true }) })
  doc.dispatchEvent(e)
  assert.equal(composer.value, '')
  assert.equal(e.defaultPrevented, false)
})

test('an open modal anywhere takes the keys', () => {
  const { doc, composer, press } = setup()
  doc.modalOpen = true
  press('a')
  assert.equal(composer.value, '')
})

test('modifier shortcuts are not forwarded; Shift is fine', () => {
  const { composer, press } = setup()
  press('k', { ctrlKey: true })
  press('k', { metaKey: true })
  press('k', { altKey: true })
  assert.equal(composer.value, '')
  press('K', { shiftKey: true })
  assert.equal(composer.value, 'K')
})

test('nothing is forwarded during IME composition', () => {
  const { composer, press } = setup()
  press('a', { isComposing: true })
  press('Process', { keyCode: 229 })
  press('a', { keyCode: 229 })
  assert.equal(composer.value, '')
})

test('nothing is forwarded while a pointer is held (a selection being extended)', () => {
  const { doc, composer, press } = setup()
  doc.dispatchEvent(new Event('pointerdown'))
  press('a')
  assert.equal(composer.value, '')
  doc.dispatchEvent(new Event('pointerup'))
  press('b')
  assert.equal(composer.value, 'b')
})

test('a key someone already handled, or a chat that is not active, is left alone', () => {
  const { composer, press, setActive } = setup()
  const handled = key('a', { target: null })
  handled.preventDefault()
  assert.equal(shouldForwardKey(handled, { doc: fakeDoc(), composer }), false)
  setActive(false)
  press('a')
  assert.equal(composer.value, '')
})

test('a disabled, read-only or detached composer receives nothing', () => {
  const { composer, press } = setup()
  composer.disabled = true
  press('a')
  composer.disabled = false
  composer.readOnly = true
  press('b')
  composer.readOnly = false
  composer.isConnected = false
  press('c')
  assert.equal(composer.value, '')
})

test('a paste with nothing focused goes to the end of the composer', () => {
  const { doc, composer } = setup()
  composer.value = 'see: '
  const e = paste('the log')
  doc.dispatchEvent(e)
  assert.equal(composer.value, 'see: the log')
  assert.equal(e.defaultPrevented, true)
})

test('a paste into a focused control, or with no text, is left alone', () => {
  const { doc, composer } = setup()
  doc.activeElement = fakeElement()
  doc.dispatchEvent(paste('x'))
  doc.activeElement = doc.body
  const empty = paste('')
  doc.dispatchEvent(empty)
  assert.equal(composer.value, '')
  assert.equal(empty.defaultPrevented, false)
})

test('stop removes every listener', () => {
  const { doc, composer, stop, press } = setup()
  stop()
  press('a')
  doc.dispatchEvent(paste('b'))
  assert.equal(composer.value, '')
})

test('hasClaim and insertAtEnd work on their own', () => {
  const doc = fakeDoc()
  assert.equal(hasClaim(doc, doc.body), false)
  assert.equal(hasClaim(doc, fakeElement({ inside: true })), true)
  const plain = new FakeComposer()
  plain.setRangeText = undefined
  plain.value = 'a'
  insertAtEnd(plain, 'b')
  assert.equal(plain.value, 'ab')
})
