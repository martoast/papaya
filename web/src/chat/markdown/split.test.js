import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { splitMarkdownBlocks } from './split.js'

test('splits at blank lines between blocks', () => {
  assert.deepEqual(splitMarkdownBlocks('# Title\n\nOne paragraph\nstill one.\n\nTwo.'), ['# Title', 'One paragraph\nstill one.', 'Two.'])
})

test('never cuts inside a code fence, even at blank lines', () => {
  const text = 'Before.\n\n```js\nconst a = 1\n\nconst b = 2\n```\n\nAfter.'
  assert.deepEqual(splitMarkdownBlocks(text), ['Before.', '```js\nconst a = 1\n\nconst b = 2\n```', 'After.'])
})

test('an open fence (still streaming) stays one block to the end', () => {
  assert.deepEqual(splitMarkdownBlocks('Intro.\n\n~~~\nline 1\n\nline 2'), ['Intro.', '~~~\nline 1\n\nline 2'])
})

test('a list with blank lines and indented continuations stays one block', () => {
  const text = '- one\n\n  more of one\n\n- two\n\nAfter the list.'
  assert.deepEqual(splitMarkdownBlocks(text), ['- one\n\n  more of one\n\n- two', 'After the list.'])
})

test('gives up on syntax that depends on the whole document', () => {
  for (const text of [
    'See [the docs][d].\n\n[d]: https://example.com',
    'A claim.[^1]\n\n[^1]: The source.',
    'Title\n=====\n\nText.',
    'Title\n---\n\nText.',
    'Text.\n\n<div>raw</div>\n\nMore.',
  ]) {
    assert.deepEqual(splitMarkdownBlocks(text), [text], text)
  }
})

test('a rule after a blank line is not a setext heading', () => {
  assert.deepEqual(splitMarkdownBlocks('Text.\n\n---\n\nMore.'), ['Text.', '---', 'More.'])
})

test('while 06 streams, every block but the last keeps its exact text', () => {
  const fixture = JSON.parse(readFileSync(new URL('../fixtures/06-long-stream.json', import.meta.url), 'utf8'))
  const texts = fixture.frames.filter((f) => f.frame.type === 'thread.stream').map((f) => f.frame.text)
  assert.ok(texts.length >= 10)
  let changedEarlier = 0
  for (let k = 1; k < texts.length; k++) {
    const a = splitMarkdownBlocks(texts[k - 1])
    const b = splitMarkdownBlocks(texts[k])
    // Every block of the previous version except its last is unchanged now.
    for (let i = 0; i < a.length - 1; i++) if (a[i] !== b[i]) changedEarlier++
  }
  assert.equal(changedEarlier, 0)
  const final = splitMarkdownBlocks(texts[texts.length - 1])
  assert.ok(final.length >= 7, `the long answer has many blocks (${final.length})`)
})
