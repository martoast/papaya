// chat.css read against the motion rules of docs/chat/14-interface-feel.md
// (checklist 1, 2, 3, 6, 7).

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./chat.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

// [selector, body] for every top-level rule (media blocks flattened).
function rules(text) {
  const out = []
  const re = /([^{}]+)\{([^{}]*)\}/g
  let m
  while ((m = re.exec(text))) out.push([m[1].trim(), m[2]])
  return out
}

const reducedStart = css.indexOf('@media (prefers-reduced-motion: reduce)')
const reduced = css.slice(reducedStart, css.indexOf('}\n}', reducedStart) + 3)
const main = css.slice(0, reducedStart) + css.slice(reducedStart + reduced.length)

function keyframes(name) {
  const at = css.indexOf(`@keyframes ${name}`)
  assert.ok(at >= 0, `keyframes ${name} exist`)
  let depth = 0
  for (let i = css.indexOf('{', at); i < css.length; i++) {
    if (css[i] === '{') depth++
    if (css[i] === '}' && --depth === 0) return css.slice(at, i + 1)
  }
  return ''
}

const animated = rules(main).filter(([sel, body]) => /\banimation:\s*(?!none)/.test(body) && !sel.startsWith('@keyframes') && !/^(from|to|\d)/.test(sel))

test('1, 2: every loop is stepped (at most 30 steps), paused unless seen, and animates only opacity or transform', () => {
  const loops = animated.filter(([, body]) => /infinite/.test(body))
  assert.ok(loops.length >= 2)
  for (const [sel, body] of loops) {
    const steps = body.match(/steps\((\d+)\)/)
    assert.ok(steps && Number(steps[1]) <= 30, `${sel} uses steps() ≤ 30`)
    assert.match(body, /animation-play-state:\s*var\(--visible-animation-state,\s*paused\)/, `${sel} is paused unless seen`)
  }
})

test('1: keyframes change only opacity and transform', () => {
  for (const name of new Set([...css.matchAll(/@keyframes\s+([\w-]+)/g)].map((m) => m[1]))) {
    const props = [...keyframes(name).matchAll(/([a-z-]+)\s*:/g)].map((m) => m[1])
    for (const p of props) assert.ok(p === 'opacity' || p === 'transform', `${name} animates ${p}`)
  }
})

test('3: every animated selector is listed in the reduced-motion block', () => {
  for (const [sel] of animated) {
    for (const one of sel.split(',').map((s) => s.trim())) {
      // The animated element's own class (the last compound's first class).
      const own = one.split(/\s+/).pop().match(/\.[\w-]+/)[0]
      assert.ok(new RegExp(`${own.replace('.', '\\.')}(?![\\w-])`).test(reduced), `${one} has a reduced-motion fallback`)
    }
  }
})

test('6, 7: small fades 150 ms, arrival 180 ms, streamed blocks 600 ms, hover 200 ms, pressed 0.97, disabled 64%', () => {
  assert.match(css, /\.chat-jump\s*\{[^}]*animation:\s*chat-fade 150ms/)
  assert.match(css, /\.chat-row-new\s*\{[^}]*animation:\s*chat-arrive 180ms cubic-bezier\(0\.32, 0\.72, 0, 1\)/)
  assert.match(keyframes('chat-arrive'), /translateY\(4px\)/)
  assert.match(css, /\.chat-block-new\s*\{[^}]*animation:\s*chat-fade 600ms/)
  assert.match(css, /\.chat-toggle\s*\{[^}]*transition:\s*background-color 200ms/)
  assert.match(css, /\.chat-toggle:active\s*\{[^}]*scale\(0\.97\)/)
  assert.match(css, /\.chat-link:disabled\s*\{[^}]*opacity:\s*0\.64/)
})
