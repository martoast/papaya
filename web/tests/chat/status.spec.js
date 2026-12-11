import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO, deskPlace } from './live-hub.js'

// The sidebar's status slot (17-layout.md 17.3; the owner's "which agent needs
// me"): one thread walked through every status as the hub reports it in the
// shell (status, pendingKind, activeRunStartedAt, lastRunStatus, lastSeq,
// offline), and the slot's word, icon, elapsed time and receding at each step;
// the page title counts the chats that need the person.

const MIN = 60_000

async function setup(page) {
  const now = Date.now()
  const hub = await liveHub(page, {
    hello: { ...HELLO },
    threads: [
      { ...threadOf({ id: 't_walk', name: 'Walker', machine: 'node:abc', cwd: '/home/dev/projects/notes', lastSeq: 3 }), machineName: 'hub', updatedAt: now - 24 * MIN, createdAt: now - 60 * MIN },
      { ...threadOf({ id: 't_other', name: 'Other', machine: 'node:def', lastSeq: 1 }), machineName: 'box', updatedAt: now - 3 * 3600_000, createdAt: now - 4 * 3600_000 },
    ],
  })
  await page.goto('/')
  return hub
}

const card = (page) => page.locator('#side .nav-card', { hasText: 'Walker' })
const slot = (page) => card(page).locator('.nav-line-1 > :last-child')

async function expectSlot(page, { word = null, age = null, recede = undefined, dim = undefined }) {
  if (word) {
    await expect(slot(page).locator('.nav-status-word')).toHaveText(word)
    await expect(slot(page).locator('svg.nav-status-icon')).toHaveCount(1)
  } else {
    await expect(slot(page)).toHaveClass(/nav-time/)
    if (age) await expect(slot(page)).toHaveText(age)
  }
  if (recede !== undefined) await expect.poll(() => card(page).getAttribute('data-recede')).toBe(recede ? 'true' : null)
  if (dim !== undefined) await expect.poll(() => card(page).getAttribute('data-dim')).toBe(dim ? 'true' : null)
}

test('one chat through every status: the slot says it, with its icon, elapsed time and receding; the title counts who needs you', async ({ page }) => {
  const hub = await setup(page)
  const base = await page.title()
  await expect(card(page)).toBeVisible()

  // 1. Idle: the age; a read idle row recedes.
  await expectSlot(page, { age: '24m', recede: true })

  // 2. Working, with the elapsed time ticking: it moves to the Working shelf
  // (Alex, 2026-12-06) with its status.
  hub.patch('t_walk', { status: 'running', activeRunStartedAt: Date.now() - 5000 })
  await expect(page.locator('#side [data-shelf="working"]')).toHaveCount(1)
  const working = card(page)
  await expect(working.locator('.nav-status-word')).toHaveText('Working')
  await expect(working.locator('svg.nav-status-icon')).toHaveCount(1)
  const first = await working.locator('.nav-elapsed').textContent()
  expect(first).toMatch(/^\d+s$/)
  await expect(working.locator('.nav-elapsed')).not.toHaveText(first, { timeout: 3000 })

  // 3. Needs approval: never recedes, back in the list; the title counts it.
  hub.patch('t_walk', { status: 'waiting', pendingKind: 'approval', activeRunStartedAt: undefined })
  await expectSlot(page, { word: 'Approval', recede: false })
  await expect(page).toHaveTitle(`(1) ${base}`)

  // 4. Approved, working again.
  hub.patch('t_walk', { status: 'running', pendingKind: '', activeRunStartedAt: Date.now() - 1000 })
  await expect(page).toHaveTitle(base)
  await expect(working.locator('.nav-status-word')).toHaveText('Working')

  // 5. Needs input.
  hub.patch('t_walk', { status: 'waiting', pendingKind: 'question', activeRunStartedAt: undefined })
  await expectSlot(page, { word: 'Input', recede: false })
  await expect(page).toHaveTitle(`(1) ${base}`)

  // 6. Answered: working.
  hub.patch('t_walk', { status: 'running', pendingKind: '', activeRunStartedAt: Date.now() })
  await expect(page).toHaveTitle(base)

  // 7. Done: a result not seen, the last run completed.
  hub.patch('t_walk', { status: 'idle', activeRunStartedAt: undefined, lastSeq: 9, lastRunStatus: 'completed', updatedAt: Date.now() })
  await expectSlot(page, { word: 'Done', recede: false })

  // 8. Opened, so read: the time again.
  await card(page).click()
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_walk"]')).toBeVisible()
  await expectSlot(page, { age: '1m' })
  await page.locator('#side .nav-card', { hasText: 'Other' }).click()

  // 9. Failed, while not open: says so.
  hub.patch('t_walk', { status: 'failed', lastSeq: 12, lastRunStatus: 'failed', lastError: 'The agent exited with status 1.' })
  await expectSlot(page, { word: 'Failed', recede: false })
  await expect(slot(page)).toHaveAttribute('title', 'The agent exited with status 1.')
  await expect(page).toHaveTitle(`(1) ${base}`)

  // 10. Opened: back to the time.
  await card(page).click()
  await expectSlot(page, { age: '1m' })
  await expect(page).toHaveTitle(base)
  await page.locator('#side .nav-card', { hasText: 'Other' }).click()

  // An interrupted run's result is not "Done".
  hub.patch('t_walk', { status: 'idle', lastSeq: 15, lastRunStatus: 'interrupted' })
  await expectSlot(page, { age: '1m' })

  // An idle agent the hub closed is not a status.
  hub.patch('t_walk', { status: 'stopped' })
  await expectSlot(page, { age: '1m' })

  // 11. Offline: the state, with the approval it was waiting for kept beside it (Sol).
  hub.patch('t_walk', { status: 'waiting', pendingKind: 'approval', offline: true })
  await expectSlot(page, { word: 'Offline' })
  await expect(slot(page)).toHaveAttribute('title', 'The machine is offline. It was waiting for approval.')
  await expect(slot(page)).toContainText('· Approval')

  // 12. Back: what the hub says now.
  hub.patch('t_walk', { offline: undefined })
  await expectSlot(page, { word: 'Approval', recede: false })

  // The hub's attention (not ready, quarantined, not sent): Failed's colour, its words, until opened.
  hub.patch('t_walk', { status: 'idle', pendingKind: '', attention: { kind: 'not_ready', text: 'claude is not installed for dev on hub' } })
  await expectSlot(page, { word: 'Failed', recede: false })
  await expect(slot(page)).toHaveAttribute('title', 'claude is not installed for dev on hub')
  await card(page).click()
  await expectSlot(page, { age: '1m' })
  await page.locator('#side .nav-card', { hasText: 'Other' }).click()
  await expectSlot(page, { age: '1m' })
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true })

  test('the list on the home screen shows the same statuses (T3 phone row), 44 px rows', async ({ page }) => {
    const hub = await setup(page)
    const base = await page.title()
    const prow = page.locator('.ph-row', { hasText: 'Walker' })
    const pslot = prow.locator('.ph-line').first().locator('> :last-child')
    const phoneSlot = async (word) => {
      if (word === null) return expect(pslot).toHaveClass(/ph-time/)
      await expect(pslot).toHaveClass(/ph-status/)
      await expect(pslot).toContainText(word)
      await expect(pslot.locator('svg.nav-status-icon')).toHaveCount(1)
    }
    await phoneSlot(null)
    await expect(pslot).toHaveText('24m')
    expect((await prow.boundingBox()).height).toBeGreaterThanOrEqual(44)
    hub.patch('t_walk', { status: 'waiting', pendingKind: 'approval' })
    await phoneSlot('Approval')
    await expect(page).toHaveTitle(`(1) ${base}`)
    hub.patch('t_walk', { status: 'waiting', pendingKind: 'question' })
    await phoneSlot('Input')
    hub.patch('t_walk', { status: 'idle', pendingKind: '', lastSeq: 9, lastRunStatus: 'completed' })
    await phoneSlot('Done')
    hub.patch('t_walk', { status: 'failed', lastSeq: 12 })
    await phoneSlot('Failed')
    hub.patch('t_walk', { offline: true })
    await phoneSlot('Offline')
  })
})

test('a terminal in the sidebar keeps its own state', async ({ page }) => {
  await liveHub(page)
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
    await fetch('/api/sessions', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ host: 'devbox-1', name: 'watcher', cols: 80, rows: 24 }) })
  })
  await page.goto('/')
  await deskPlace(page, 'Terminals')
  const row = page.locator('.app-page[data-page="terminals"] .nav-slim', { hasText: 'watcher' })
  await expect(row).toBeVisible()
  await row.click()
  await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
  await deskPlace(page, 'Terminals')
  await expect(row).toHaveAttribute('data-state', 'connected')
})
