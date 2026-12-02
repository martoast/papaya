// Rules for every source file of the chat module, checked by reading them:
// no raw HTML sinks, no code from strings, nothing left over from debugging.

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = fileURLToPath(new URL('.', import.meta.url))

function sources(dir) {
  const out = []
  for (const name of readdirSync(dir)) {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) {
      if (name !== 'fixtures') out.push(...sources(path))
    } else if (/\.(js|jsx)$/.test(name) && !name.endsWith('.test.js')) {
      out.push(path)
    }
  }
  return out
}

// Spelled in pieces so this file does not match itself if the rule changes.
const FORBIDDEN = [
  ['inner' + 'HTML', /innerHTML/],
  ['outer' + 'HTML', /outerHTML/],
  ['insertAdjacent' + 'HTML', /insertAdjacentHTML/],
  ['dangerouslySet' + 'InnerHTML', /dangerouslySetInnerHTML/],
  ['ev' + 'al(', /\beval\s*\(/],
  ['new ' + 'Function', /new\s+Function\b/],
  ['console' + '.log', /console\.log/],
  ['TO' + 'DO', /\bTODO\b/],
  ['FIX' + 'ME', /\bFIXME\b/],
]

test('the chat sources use no HTML sinks, no eval and leave no debugging behind', () => {
  const files = sources(root)
  assert.ok(files.length >= 10, 'sources are found')
  for (const file of files) {
    const text = readFileSync(file, 'utf8')
    for (const [name, pattern] of FORBIDDEN) {
      assert.equal(pattern.test(text), false, `${file} contains ${name}`)
    }
  }
})
