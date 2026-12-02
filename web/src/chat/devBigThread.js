// A synthetic thread for the scrolling test (U2 acceptance: a 2,000-row
// thread scrolls). Each turn is a user message, three folded work items and a
// Markdown answer: two visible rows and one fold line per turn.

const T = 't_big'
const t0 = 1764655200000

/**
 * @param {number} rows  about how many visible rows (user message + answer per turn)
 * @returns {{about: string, frames: Array}}
 */
export function bigThread(rows = 2000) {
  const turns = Math.ceil(rows / 2)
  const runs = []
  const items = []
  let pos = 1000000
  for (let n = 1; n <= turns; n++) {
    const run = `r_${n}`
    const at = t0 + n * 60000
    runs.push({ id: run, threadId: T, ordinal: n, userItemId: `u${n}`, status: 'completed', origin: 'human', hop: 0, requestedAt: at, startedAt: at, completedAt: at + 42000 })
    const item = (id, type, payload, extra = {}) =>
      items.push({ id, threadId: T, runId: run, pos: (pos += 100), type, status: 'completed', payload, startedAt: at, completedAt: at + 1000, updatedAt: at, ...extra })
    item(`u${n}`, 'user_message', { text: `Question ${n}: what does step ${n} change?`, intent: 'turn', sender: { kind: 'human' } })
    item(`c${n}`, 'command', { input: `npm test -- --grep step-${n}`, exitCode: 0 })
    item(`r${n}`, 'file_read', { path: `/home/dev/projects/demo/src/step${n}.js` })
    item(`e${n}`, 'file_change', { path: `/home/dev/projects/demo/src/step${n}.js`, kind: 'edit', additions: n % 7, deletions: n % 3 })
    item(`a${n}`, 'assistant_message', {
      final: true,
      text: `Step **${n}** now validates its input.\n\n- reads \`src/step${n}.js:${n}\`\n- adds ${n % 7} lines\n\n\`\`\`js\nexport const step${n} = (x) => check(x)\n\`\`\``,
    })
  }
  const thread = { id: T, owner: 'owner@example.com', name: 'Echo', title: 'A long thread', machine: 'hub', agent: 'claude', status: 'idle', lastSeq: 1, createdAt: t0, updatedAt: t0 }
  return {
    about: `Synthetic: ${turns} finished turns, about ${rows} rows.`,
    frames: [
      { at: 0, frame: { type: 'thread.snapshot', threadId: T, seq: 1, thread, runs, items, requests: [] } },
      { at: 0, frame: { type: 'thread.synced', threadId: T, seq: 1 } },
    ],
  }
}
