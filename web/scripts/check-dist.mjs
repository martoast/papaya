// Checks that a production build (`npm run build`) carries no chat test
// code: no fixture entry, no mock socket, no recorded fixtures. Run after the
// build: `npm run check:dist`. Exits non-zero and names each hit.

import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'

const dir = process.argv[2] ?? 'dist'

// Strings that exist only in the fixture entry, the mock and the fixtures.
const MARKERS = [
  'chat-fixture', // the query parameter
  'papayaChatMock', // window global set by devFixture.js
  'papayaChatStats',
  'papayaChatDev',
  'loseNextAck', // the mock's test controls
  'refuseNext',
  'FixtureWebSocket',
  'mock://fixture',
  '01-plain-answer', // fixture file names
  '06-long-stream',
  '_expect', // the fixture marker frame
  'A long thread', // the synthetic thread
]

function files(root) {
  const out = []
  for (const name of readdirSync(root)) {
    const path = join(root, name)
    if (statSync(path).isDirectory()) out.push(...files(path))
    else if (/\.(js|html|css|json|map)$/.test(name)) out.push(path)
  }
  return out
}

const list = files(dir)
if (!list.some((f) => f.endsWith('index.html'))) {
  console.error(`${dir} has no index.html: build first`)
  process.exit(2)
}
const hits = []
for (const file of list) {
  if (/devFixture|fixtures?[-/]/.test(file)) hits.push(`${file}: a fixture or fixture-entry file is in the build`)
  const text = readFileSync(file, 'utf8')
  for (const m of MARKERS) if (text.includes(m)) hits.push(`${file}: contains "${m}"`)
}
if (hits.length) {
  console.error(`The production build carries chat test code:\n${hits.join('\n')}`)
  process.exit(1)
}
const indexHtml = readFileSync(join(dir, 'index.html'), 'utf8')
const bootTag = indexHtml.match(/<script\s+src="\/boot\.js"[^>]*><\/script>/)
if (!bootTag || !bootTag[0].includes('data-chat-js=') || !bootTag[0].includes('data-chat-css=')) {
  console.error(`${dir}/index.html: <script src="/boot.js"> is missing data-chat-js / data-chat-css preload hints`)
  process.exit(1)
}
console.log(`ok: ${list.length} files, no chat test code, chat preload hints stamped`)
