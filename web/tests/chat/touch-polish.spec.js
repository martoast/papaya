import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Three small things from the owner's first day on the new version:
// a file change waiting for approval says what it wants, not that it is done;
// on touch the row's ⋯ never sits over its age; the page's old dock (keys and
// round mic) is not over the list or a chat.

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a', status: 'waiting' }), machineName: 'hub', pendingKind: 'approval', updatedAt: T0 - 60_000 },
  { ...threadOf({ id: 't_b', name: 'Bravo', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 - 8 * 3_600_000 },
]
const waitingWrite = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'make notes.txt' }, updatedAt: T0 },
  { id: 'fc1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'file_change', status: 'waiting', payload: { path: '/home/dev/notes.txt', kind: 'create', additions: 0, deletions: 0 }, updatedAt: T0, startedAt: T0 },
]

test('a file change waiting for approval reads "Wants to create <file> · needs approval", without +0 −0', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads() })
  hub.items.set('t_a', waitingWrite)
  hub.runs.set('t_a', [{ id: 'r_1', status: 'running', startedAt: T0 }])
  await page.goto('/')
  await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
  const row = page.locator('.chat-host[data-chat-tab-id="chat:t_a"] .chat-work-line', { hasText: 'notes.txt' })
  await expect(row).toContainText('Wants to create')
  await expect(row).toContainText('needs approval')
  await expect(row).not.toContainText('Created')
  await expect(row).not.toContainText('+0')
})

test.describe('touch', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('the ⋯ button never sits over a row\'s age or status', async ({ page }) => {
    await liveHub(page, { threads: threads() })
    await page.goto('/')
    for (const name of ['Alpha', 'Bravo']) {
      const card = page.locator('#side .nav-card', { hasText: name })
      await expect(card).toBeVisible()
      const more = await page.getByRole('button', { name: `More for ${name}` }).boundingBox()
      const slot = await card.locator('.nav-line-1 > :last-child').boundingBox()
      expect(slot.x + slot.width).toBeLessThanOrEqual(more.x + 1)
    }
  })

  test('the old dock (keys, round mic) is not over the list or a chat; a terminal still has it', async ({ page }) => {
    await liveHub(page, { threads: threads() })
    await page.goto('/')
    await expect(page.locator('#side .nav-card', { hasText: 'Bravo' })).toBeVisible()
    await expect(page.locator('#dock')).toBeHidden()
    await page.locator('#side .nav-card', { hasText: 'Bravo' }).tap()
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toBeVisible()
    await expect(page.locator('#dock')).toBeHidden()
    await expect(page.locator('#mic')).toBeHidden()
    // A terminal in front: the keys are back.
    await page.locator('.chat-host[data-chat-tab-id="chat:t_b"]').getByRole('button', { name: 'Back to chats' }).tap()
    await page.locator('#side [data-shelf="terminals"]').getByRole('button', { name: 'New terminal' }).tap()
    await page.locator('[data-act="connect"]').tap()
    await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
    await expect(page.locator('#dock')).toBeVisible()
    // At the bottom of the screen (above the keyboard), never at the top.
    const dock = await page.locator('#dock').boundingBox()
    const term = await page.locator('.term-host[data-active="true"]').boundingBox()
    expect(dock.y).toBeGreaterThanOrEqual(term.y + term.height - 1)
    expect(dock.y + dock.height).toBeGreaterThan(844 - 120)
    // The round mic (when voice is set up) is in that row, not floating.
    expect(await page.locator('#mic').evaluate((m) => m.closest('#dock') !== null)).toBe(true)
  })
})
