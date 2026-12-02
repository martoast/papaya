import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createVisibleAnimations, STATE_PROPERTY } from './visibleAnimation.js'

function fakeEnv({ visible = true, reduced = false, observer = true } = {}) {
  const doc = new EventTarget()
  doc.visibilityState = visible ? 'visible' : 'hidden'
  const media = new EventTarget()
  media.matches = reduced
  const observers = []
  class FakeIO {
    constructor(cb) {
      this.cb = cb
      this.targets = new Set()
      observers.push(this)
    }
    observe(el) {
      this.targets.add(el)
    }
    unobserve(el) {
      this.targets.delete(el)
    }
    disconnect() {
      this.targets.clear()
      this.disconnected = true
    }
    fire(el, isIntersecting) {
      this.cb([{ target: el, isIntersecting }])
    }
  }
  const env = {
    doc,
    matchMedia: () => media,
    IntersectionObserverImpl: observer ? FakeIO : undefined,
  }
  return { env, doc, media, observers }
}

function fakeElement() {
  const props = new Map()
  return {
    style: {
      willChange: '',
      setProperty: (k, v) => props.set(k, v),
      removeProperty: (k) => props.delete(k),
    },
    get state() {
      return props.get(STATE_PROPERTY)
    },
  }
}

test('an element is paused until it is seen, and runs while seen', () => {
  const { env, observers } = fakeEnv()
  const anim = createVisibleAnimations(env)
  const el = fakeElement()
  anim.mark(el)
  assert.equal(el.state, 'paused')
  assert.equal(el.style.willChange, '')
  observers[0].fire(el, true)
  assert.equal(el.state, 'running')
  assert.equal(el.style.willChange, 'transform, opacity')
  observers[0].fire(el, false)
  assert.equal(el.state, 'paused')
  assert.equal(el.style.willChange, '')
})

test('a hidden document pauses every element, and showing it resumes them', () => {
  const { env, doc, observers } = fakeEnv()
  const anim = createVisibleAnimations(env)
  const el = fakeElement()
  anim.mark(el)
  observers[0].fire(el, true)
  doc.visibilityState = 'hidden'
  doc.dispatchEvent(new Event('visibilitychange'))
  assert.equal(el.state, 'paused')
  doc.visibilityState = 'visible'
  doc.dispatchEvent(new Event('visibilitychange'))
  assert.equal(el.state, 'running')
})

test('reduced motion keeps every element paused, and follows a change of the setting', () => {
  const { env, media, observers } = fakeEnv({ reduced: true })
  const anim = createVisibleAnimations(env)
  const el = fakeElement()
  anim.mark(el)
  observers[0].fire(el, true)
  assert.equal(el.state, 'paused')
  media.matches = false
  media.dispatchEvent(new Event('change'))
  assert.equal(el.state, 'running')
})

test('unmark clears the element and the last unmark detaches everything', () => {
  const { env, doc, observers } = fakeEnv()
  const anim = createVisibleAnimations(env)
  const a = fakeElement()
  const b = fakeElement()
  const offA = anim.mark(a)
  anim.mark(b)
  assert.equal(observers.length, 1, 'one observer for all elements')
  offA()
  assert.equal(a.state, undefined)
  assert.equal(observers[0].targets.has(a), false)
  anim.unmark(b)
  assert.equal(anim.size, 0)
  assert.equal(observers[0].disconnected, true)
  // A late visibility change touches nothing.
  doc.dispatchEvent(new Event('visibilitychange'))
  assert.equal(b.state, undefined)
})

test('an entry for an element no longer marked is ignored', () => {
  const { env, observers } = fakeEnv()
  const anim = createVisibleAnimations(env)
  const a = fakeElement()
  const b = fakeElement()
  anim.mark(a)
  observers[0].fire(b, true)
  assert.equal(b.state, undefined)
})

test('without IntersectionObserver an element counts as seen', () => {
  const { env } = fakeEnv({ observer: false })
  const anim = createVisibleAnimations(env)
  const el = fakeElement()
  anim.mark(el)
  assert.equal(el.state, 'running')
})
