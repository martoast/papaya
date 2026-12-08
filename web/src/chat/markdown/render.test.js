import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { parse, render, safeHref, filePath, endsInOpenFence } from './render.js'

function CodeBlock() {
  return null
}

// A vnode tree as plain data: [tag, props, ...children] or a string.
function plain(node) {
  if (node === null || node === undefined || node === false) return ''
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(plain)
  const tag = typeof node.type === 'string' ? node.type : node.type === CodeBlock ? 'CodeBlock' : 'component'
  const { children, ...props } = node.props ?? {}
  const kids = children === undefined ? [] : Array.isArray(children) ? children : [children]
  return [tag, props, ...kids.map(plain)]
}
const md = (text, opts = {}) => plain(render(parse(text, opts.breaks), { CodeBlock, ...opts }))
const tags = (tree, out = new Set()) => {
  if (Array.isArray(tree)) {
    if (typeof tree[0] === 'string' && tree[1] && typeof tree[1] === 'object' && !Array.isArray(tree[1])) {
      out.add(tree[0])
      tree.slice(2).forEach((c) => tags(c, out))
    } else tree.forEach((c) => tags(c, out))
  }
  return out
}
const text = (tree) => (Array.isArray(tree) ? (typeof tree[0] === 'string' && tree[1] && !Array.isArray(tree[1]) && typeof tree[1] === 'object' ? tree.slice(2) : tree).map(text).join('') : String(tree))

test('common Markdown becomes the matching elements', () => {
  const t = tags(md('# Title\n\nSome **bold**, *em*, ~~gone~~ and `code`.\n\n- a\n- b\n\n1. one\n\n> quoted\n\n---\n\n| a | b |\n|:-|-:|\n| 1 | 2 |'))
  for (const tag of ['h3', 'p', 'strong', 'em', 's', 'code', 'ul', 'li', 'ol', 'blockquote', 'hr', 'div', 'table', 'thead', 'tbody', 'tr', 'th', 'td']) {
    assert.ok(t.has(tag), tag)
  }
})

test('raw HTML from the model is text, never an element', () => {
  const tree = md('Hello <script>alert(1)</script> and <img src=x onerror="alert(2)">\n\n<iframe src="https://evil.example"></iframe>')
  const t = tags(tree)
  for (const bad of ['script', 'img', 'iframe']) assert.equal(t.has(bad), false, bad)
  const all = JSON.stringify(tree)
  assert.ok(all.includes('<script>alert(1)</script>'))
  assert.ok(all.includes('onerror'))
})

test('the XSS fixture renders as text', () => {
  const fixture = JSON.parse(readFileSync(new URL('../fixtures/05-attachments-xss-agent-message.json', import.meta.url), 'utf8'))
  const texts = fixture.frames.filter((f) => f.frame.type === 'thread.event' && f.frame.event.kind === 'item').map((f) => f.frame.event.payload.payload?.text).filter((x) => typeof x === 'string')
  assert.ok(texts.length)
  for (const s of texts) {
    const t = tags(md(s))
    for (const bad of ['script', 'img', 'iframe', 'object', 'embed', 'svg', 'style']) assert.equal(t.has(bad), false, `${bad} in ${s.slice(0, 40)}`)
    const links = []
    const walk = (n) => Array.isArray(n) && (n[0] === 'a' ? links.push(n[1].href) : n.forEach(walk))
    walk(md(s))
    for (const href of links) assert.ok(safeHref(href), href)
  }
})

test('a token type the map does not name renders as its text', () => {
  const tokens = [
    { type: 'mystery_block', content: 'block text kept', children: null },
    { type: 'inline', content: '', children: [{ type: 'mystery_inline', content: 'inline text kept' }] },
  ]
  const tree = plain(render(tokens, { CodeBlock }))
  const all = JSON.stringify(tree)
  assert.ok(all.includes('block text kept'))
  assert.ok(all.includes('inline text kept'))
  assert.equal(tags(tree).has('mystery_block'), false)
})

test('links: only http, https and mailto; external ones open safely', () => {
  const tree = md('[a](https://example.com) [b](javascript:alert(1)) [c](mailto:x@example.com) [d](data:text/html,x) [e](file:///etc/passwd)')
  const links = []
  const walk = (n) => Array.isArray(n) && (n[0] === 'a' ? links.push(n[1]) : n.forEach(walk))
  walk(tree)
  assert.deepEqual(links.map((l) => l.href), ['https://example.com', 'mailto:x@example.com'])
  assert.equal(links[0].target, '_blank')
  assert.equal(links[0].rel, 'noopener noreferrer')
  assert.equal(links[1].target, undefined)
})

test('an image is a link to its address, never loaded', () => {
  const tree = md('![chart](https://tracker.example/p.png) ![local](data:image/png;base64,AAAA)')
  assert.equal(tags(tree).has('img'), false)
  const all = JSON.stringify(tree)
  assert.ok(all.includes('Image: chart'))
  assert.ok(all.includes('Image: local'))
})

test('task list items show a disabled checkbox', () => {
  const tree = md('- [ ] todo\n- [x] done')
  const boxes = []
  const walk = (n) => Array.isArray(n) && (n[0] === 'input' ? boxes.push(n[1]) : n.forEach(walk))
  walk(tree)
  assert.deepEqual(boxes.map((b) => [b.checked, b.disabled]), [[false, true], [true, true]])
  assert.ok(JSON.stringify(tree).includes('todo'))
})

test('file paths in inline code become chips', () => {
  assert.deepEqual(filePath('deploy/deploy.sh:41'), { path: 'deploy/deploy.sh', line: 41, endLine: null })
  assert.deepEqual(filePath('src/a.ts#L10-L20'), { path: 'src/a.ts', line: 10, endLine: 20 })
  assert.deepEqual(filePath('/etc/hosts'), { path: '/etc/hosts', line: null, endLine: null })
  assert.deepEqual(filePath('internal/x.go:12:5'), { path: 'internal/x.go', line: 12, endLine: null })
  for (const no of ['npm test', 'v1.2.3', 'example.com', 'https://a.b/c.js', 'x', 'a.b']) assert.equal(filePath(no), null, no)
  const tree = md('See `deploy/deploy.sh:41` and `npm test`.')
  const all = JSON.stringify(tree)
  assert.ok(all.includes('"chat-path"'))
})

test('fences go to the code block with their info; an open last fence is marked', () => {
  const tree = md('```js title=a.js\nconst a = 1\n```')
  assert.equal(tree[0][0], 'CodeBlock')
  assert.equal(tree[0][1].info, 'js title=a.js')
  assert.equal(tree[0][1].code, 'const a = 1\n')
  assert.equal(endsInOpenFence('x\n\n```js\nconst'), true)
  assert.equal(endsInOpenFence('```js\nconst\n```'), false)
  assert.equal(endsInOpenFence('````\n```\nstill open'), true)
})

test('single line breaks are kept for user messages', () => {
  assert.ok(tags(md('one\ntwo', { breaks: true })).has('br'))
  assert.equal(tags(md('one\ntwo')).has('br'), false)
})

test('headings stay small: # is shown as h3 with its level as a class', () => {
  const tree = md('# A\n\n###### B')
  assert.equal(tree[0][0], 'h3')
  assert.equal(tree[0][1].class, 'chat-h1')
  assert.equal(tree[1][0], 'h6')
})

test('parse with cache:false does not evict settled blocks from the shared LRU cache', () => {
  const settled = 'settled-message-' + 'a'.repeat(64)
  const first = parse(settled, false)
  // Simulate streaming prefixes without caching them: must not evict settled entries.
  const bigPrefix = 'streaming-' + 'x'.repeat(250_000)
  for (let i = 0; i < 12; i++) {
    const tokens = parse(bigPrefix + i, false, { cache: false })
    assert.ok(Array.isArray(tokens) && tokens.length > 0)
  }
  assert.equal(parse(settled, false), first, 'settled block stayed cached by identity')
})
