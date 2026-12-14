import { test } from 'node:test'
import assert from 'node:assert/strict'
import { usageKey, limitsFor, summarize, resetText, paceOf, levelOf, usageLine, checkedText } from './usage.js'

const NOW = Date.UTC(2026, 11, 6, 12, 0, 0)

test('keys follow the account: a hub account, or the machine sign-in', () => {
  assert.equal(usageKey({ account: 'hub:abc', driver: 'claude' }, 'box'), 'hub:abc')
  assert.equal(usageKey({ account: '', driver: 'codex' }, 'box'), 'machine:box:codex')
  assert.equal(usageKey({ account: '', driver: 'codex' }, ''), '')
})

test('the headline is the tightest window, with levels', () => {
  const s = summarize(
    {
      checkedAt: NOW,
      windows: [
        { id: 'five_hour', kind: 'session', label: 'Session', usedPercent: 38, resetsAt: NOW + 90 * 60000, windowMins: 300 },
        { id: 'seven_day', kind: 'weekly', label: 'Weekly', usedPercent: 85.4, resetsAt: NOW + 3 * 86400000, windowMins: 10080 },
      ],
    },
    NOW,
  )
  assert.equal(s.windows[0].left, 62)
  assert.equal(s.windows[0].reset, 'in 1h 30m')
  assert.equal(s.headline.id, 'seven_day')
  assert.equal(s.headline.left, 15)
  assert.equal(s.headline.level, 'low')
  assert.match(usageLine(s), /^Session 62% left \(resets in 1h 30m\) · Weekly 15% left/)
})

test('levels, reset text and pace', () => {
  assert.equal(levelOf(0), 'out')
  assert.equal(levelOf(20), 'low')
  assert.equal(levelOf(21), 'ok')
  assert.equal(resetText(NOW + 42 * 60000, NOW), 'in 42m')
  assert.equal(resetText(NOW - 1, NOW), 'resetting now')
  assert.equal(resetText(0, NOW), '')
  // Half the 5 hours gone: 50% used is on pace, 80% ahead, 10% under.
  const w = { windowMins: 300, resetsAt: NOW + 150 * 60000 }
  assert.equal(paceOf({ ...w, usedPercent: 50 }, NOW), 'on')
  assert.equal(paceOf({ ...w, usedPercent: 80 }, NOW), 'ahead')
  assert.equal(paceOf({ ...w, usedPercent: 10 }, NOW), 'under')
})

test('unavailable readings say why; nothing known is null', () => {
  assert.equal(limitsFor({}, 'hub:x'), null)
  assert.equal(limitsFor({ 'hub:x': { windows: [] } }, ''), null)
  const s = summarize({ windows: [], unavailable: { reason: 'unsupported' } }, NOW)
  assert.equal(s.headline, null)
  assert.equal(usageLine(s), 'Usage is not reported for this provider')
  const kept = summarize({ windows: [{ id: 'seven_day', label: 'Weekly', usedPercent: 10 }], unavailable: { reason: 'failed', message: 'x' } }, NOW)
  assert.equal(kept.headline.left, 90, 'the last good reading still shows')
})

test('an account without numbers links to the provider\'s own page (https only)', () => {
  const s = summarize({ windows: [], unavailable: { reason: 'unsupported', message: 'ChatGPT does not tell Papaya' }, external: { label: 'ChatGPT usage', url: 'https://chatgpt.com/#settings/Usage' } }, NOW)
  assert.equal(s.note, 'ChatGPT does not tell Papaya')
  assert.deepEqual(s.external, { label: 'ChatGPT usage', url: 'https://chatgpt.com/#settings/Usage' })
  assert.equal(summarize({ windows: [], external: { label: 'x', url: 'javascript:alert(1)' } }, NOW).external, null)
})

test('a reading over 20 minutes old says when it was made', () => {
  assert.equal(checkedText(NOW - 5 * 60000, NOW), '')
  assert.match(checkedText(NOW - 40 * 60000, NOW), /^checked \d\d:\d\d$/)
  assert.match(checkedText(NOW - 30 * 3600000, NOW), /^checked [A-Z][a-z]{2} \d\d:\d\d$/)
  const s = summarize({ checkedAt: NOW - 3600000, windows: [{ id: 'seven_day', label: 'Weekly', usedPercent: 10 }] }, NOW)
  assert.match(s.checked, /^checked /)
  assert.match(usageLine(s), /Weekly 90% left · checked /)
})

test('why an account shows no usage', async () => {
  const { noUsageWhy } = await import('./usage.js')
  assert.match(noUsageWhy({ ready: false }, 'mac'), /needs a new sign-in/)
  assert.match(noUsageWhy({ driver: 'gemini', account: '' }, 'mac'), /signed in on the machine itself/)
  assert.match(noUsageWhy({ driver: 'gemini', account: 'hub:acct_1' }, 'mac'), /not read yet/)
})
