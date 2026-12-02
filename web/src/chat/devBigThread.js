// A synthetic thread for the scrolling tests (U2 acceptance: a 2,000-row
// thread scrolls). Each turn is a user message, three folded work items and a
// Markdown answer: two visible rows and one fold line per turn. Test builds
// only (see devFixture.js).
//
// Every command's output is left out of the snapshot (bodyOmitted), so opening
// it exercises the body loader. With `snapshotTurns`, the snapshot holds only
// the newest turns and the rest come through history pages.

const T = 't_big'
const t0 = 1764655200000

function turnItems(n, pos) {
  const run = `r_${n}`
  const at = t0 + n * 60000
  const items = []
  const item = (id, type, payload, extra = {}) =>
    items.push({ id, threadId: T, runId: run, pos: pos + items.length * 100, type, status: 'completed', payload, startedAt: at, completedAt: at + 1000, updatedAt: at, ...extra })
  item(`u${n}`, 'user_message', { text: `Question ${n}: what does step ${n} change?`, intent: 'turn', sender: { kind: 'human' } })
  item(`c${n}`, 'command', { input: `npm test -- --grep step-${n}`, exitCode: 0 }, { bodyOmitted: true })
  item(`r${n}`, 'file_read', { path: `/home/dev/projects/demo/src/step${n}.js` })
  item(`e${n}`, 'file_change', { path: `/home/dev/projects/demo/src/step${n}.js`, kind: 'edit', additions: n % 7, deletions: n % 3 })
  item(`a${n}`, 'assistant_message', {
    final: true,
    text: `Step **${n}** now validates its input.\n\n- reads \`src/step${n}.js:${n}\`\n- adds ${n % 7} lines\n\n\`\`\`js\nexport const step${n} = (x) => check(x)\n\`\`\``,
  })
  return { items, run: { id: run, threadId: T, ordinal: n, userItemId: `u${n}`, status: 'completed', origin: 'human', hop: 0, requestedAt: at, startedAt: at, completedAt: at + 42000 } }
}

/**
 * @param {number} rows  about how many visible rows (user message + answer per turn)
 * @param {{snapshotTurns?: number, pageTurns?: number}} [o]
 * @returns {{fixture: {about: string, frames: Array}, loadItem: (id: string) => Promise<object>, loadHistory: (threadId: string, cursor: string) => Promise<object>}}
 */
export function bigThread(rows = 2000, { snapshotTurns = 0, pageTurns = 50 } = {}) {
  const turns = Math.ceil(rows / 2)
  const all = []
  for (let n = 1; n <= turns; n++) all.push(turnItems(n, 1000000 + n * 1000))
  const first = snapshotTurns > 0 ? Math.max(0, turns - snapshotTurns) : 0
  const inSnapshot = all.slice(first)
  const cursorFor = (start) => (start > 0 ? `before:${start}` : undefined)
  const thread = { id: T, owner: 'owner@example.com', name: 'Echo', title: 'A long thread', machine: 'hub', agent: 'claude', status: 'idle', lastSeq: 1, createdAt: t0, updatedAt: t0 }
  const snapshot = {
    type: 'thread.snapshot',
    threadId: T,
    seq: 1,
    thread,
    runs: inSnapshot.map((t) => t.run),
    items: inSnapshot.flatMap((t) => t.items),
    requests: [],
    ...(cursorFor(first) ? { historyCursor: cursorFor(first) } : {}),
  }
  return {
    fixture: {
      about: `Synthetic: ${turns} finished turns, about ${rows} rows${first ? `, ${first} turns behind history` : ''}.`,
      frames: [
        { at: 0, frame: snapshot },
        { at: 0, frame: { type: 'thread.synced', threadId: T, seq: 1 } },
      ],
    },
    // Runs of earlier turns are not on the wire; their items fold by run id only
    // when the run is known, so history items here are shown unfolded.
    async loadHistory(threadId, cursor) {
      const end = Number(String(cursor).split(':')[1])
      const start = Math.max(0, end - pageTurns)
      return { items: all.slice(start, end).flatMap((t) => t.items), nextCursor: cursorFor(start) ?? null }
    },
    async loadItem(id) {
      const n = Number(id.slice(1))
      return { payload: { input: `npm test -- --grep step-${n}`, exitCode: 0, output: `ok ${n} tests passed\n` } }
    },
  }
}
