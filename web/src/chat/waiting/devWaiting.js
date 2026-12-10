// Dev preview of "Waiting on you": `?chat-fixture=<name>&chat-waiting=<preset>`
// shows the entry and its sheet over the fixture, driven by an in-memory hub
// (mixed: one of each kind; decisions: only the Conductor's; empty: nothing).
// Answers and dismissals work as the hub's would (devFixture.js).

import { WAITING_EVENT, WaitingError, answerBody, cleanItems, sortItems } from './waiting.js'

const MIN = 60000

/** The preset's items, their times relative to now; [] for empty or an unknown name. */
export function waitingPreset(name, now = Date.now()) {
  const decision = {
    id: 'w_dec1',
    kind: 'decision',
    chatId: 't_conductor',
    chatName: 'Conductor',
    title: 'Deploy the Suite fix tonight or wait for Ariosto?',
    context:
      'The invoice-rounding fix for fullstack-suite is merged and its tests pass. Ariosto owns the deploy window; the last deploy he was told about was on Monday. ' +
      'Deploying now would fix the three invoices customers flagged today, but it restarts the app for about 20 seconds while people may be using it. ' +
      'Waiting means the fix goes out with tomorrow morning’s planned release, after Ariosto has seen it.\n\n' +
      'I can also deploy to staging now and leave production for tomorrow.',
    options: [{ label: 'Deploy tonight' }, { label: 'Staging only' }, { label: 'Wait for Ariosto' }],
    at: now - 4 * MIN,
  }
  const items = {
    approval: { id: 'w_app1', kind: 'approval', chatId: 't_demo1', chatName: 'papaya · waiting-ui', title: 'Run: docker compose up -d --force-recreate', context: 'In ~/projects/bolt-crm. The agent changed .env and wants the container recreated.', options: [], at: now - 12 * MIN },
    question: { id: 'w_q1', kind: 'question', chatId: 't_demo2', chatName: 'kiru-site', title: 'Which hero image?', context: 'Three candidates are in /var/tmp/kiru-hero.', options: [{ label: 'A' }, { label: 'B' }, { label: 'C' }], at: now - 95 * MIN },
    asked: { id: 'w_ask1', kind: 'asked', chatId: 't_demo3', chatName: 'titan', title: 'Should I drop the old migrations table?', context: 'It ended its turn: “The table schema_old has 0 rows since June. Drop it, or keep it for now?”', options: [], at: now - 26 * 60 * MIN },
  }
  const decision2 = { id: 'w_dec2', kind: 'decision', chatId: 't_conductor', chatName: 'Conductor', title: 'Two agents want the box: which goes first?', context: 'tuber’s render and propfilm’s build both need most of the CPU.', options: [{ label: 'tuber first' }, { label: 'propfilm first' }], at: now - 40 * MIN }
  switch (name) {
    case 'mixed':
      return sortItems(cleanItems([decision, items.approval, items.question, items.asked, decision2]))
    case 'decisions':
      return sortItems(cleanItems([decision, decision2]))
    default:
      return []
  }
}

/** A hub in memory: list, answer and dismiss as the real routes, announcing changes on win. */
export function createFakeWaitingApi(items, { win = globalThis, answered = [] } = {}) {
  let list = sortItems(cleanItems(items))
  const changed = () => win.dispatchEvent?.(new Event(WAITING_EVENT))
  const take = (id) => {
    const it = list.find((x) => x.id === id)
    if (!it) throw new WaitingError(404, 'That is no longer waiting.')
    if (it.kind !== 'decision') throw new WaitingError(409, 'That one is answered in its chat.')
    list = list.filter((x) => x.id !== id)
    return it
  }
  return {
    answered,
    async list() {
      return list.map((x) => ({ ...x, options: x.options.map((o) => ({ ...o })) }))
    },
    async answer(id, answer) {
      const body = answerBody(answer)
      if (!body) throw new WaitingError(0, 'Pick an option or write an answer.')
      take(id)
      answered.push({ id, ...body })
      changed()
    },
    async dismiss(id) {
      take(id)
      answered.push({ id, dismissed: true })
      changed()
    },
  }
}
