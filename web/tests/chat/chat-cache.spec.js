import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// The persistent transcript cache is OFF (Sol, review of 54fc9b6, blocking 1
// and 2): no chat is kept in this browser, and every load deletes the
// database earlier builds left on the owner's devices. The in-memory pages
// and load-on-press stay. Settings › Clear saved chats stays and is harmless.

const T0 = Date.now()
const threads = () => [{ ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'devbox' }]
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Hello there' }, updatedAt: T0 - 60_000 },
  { id: 'a1', threadId: 't_a', runId: 'r_1', pos: 3, type: 'assistant_message', status: 'completed', payload: { text: 'THE-ANSWER' }, updatedAt: T0 - 58_000 },
]
const DB = 'papaya-chat-cache'
// Never opens the database (opening would create it): only lists them.
const hasDb = (page) => page.evaluate(async (name) => (await indexedDB.databases()).some((d) => d.name === name), DB)

/** What an earlier build left: the database with a copy of t_a in it. */
async function seedOldCopy(page) {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await page.evaluate(
    (name) =>
      new Promise((resolve) => {
        const req = indexedDB.open(name, 1)
        req.onupgradeneeded = () => req.result.createObjectStore('threads', { keyPath: 'id' })
        req.onsuccess = () => {
          const t = req.result.transaction('threads', 'readwrite')
          t.objectStore('threads').put({ id: 't_a', savedAt: Date.now(), seq: 3, chars: 10, frame: { type: 'thread.snapshot', threadId: 't_a', seq: 3, thread: { id: 't_a', name: 'Alpha' }, runs: [], items: [{ id: 'old', threadId: 't_a', pos: 1, type: 'assistant_message', status: 'completed', payload: { text: 'OLD-COPY' } }], requests: [] } })
          t.oncomplete = () => {
            req.result.close()
            resolve()
          }
        }
      }),
    DB,
  )
  expect(await hasDb(page)).toBe(true)
}

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

test('what an earlier build kept is deleted on load and never painted', async ({ page }) => {
  await seedOldCopy(page)
  // A hub slow to answer the thread: an old copy, if read, would show first.
  const hub = await liveHub(page, { threads: threads(), snapshotDelay: 2500 })
  hub.items.set('t_a', items)
  await page.goto('/')
  await expect.poll(() => hasDb(page), { timeout: 6000 }).toBe(false)
  await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
  const view = page.locator('.chat-host[data-active="true"]')
  await page.waitForTimeout(1200)
  await expect(view).not.toContainText('OLD-COPY')
  await expect(view).toContainText('THE-ANSWER', { timeout: 6000 })
  await expect(view).not.toContainText('OLD-COPY')
})

test('nothing is kept: a chat opened and settled writes no database; a reload paints only what the hub sends', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const hub = await liveHub(page, { threads: threads() })
  hub.items.set('t_a', items)
  await page.goto('/')
  await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
  await expect(page.locator('.chat-host[data-active="true"]')).toContainText('THE-ANSWER')
  // A message and its run settle; the old cache saved 1.5 s after that.
  await page.locator('.chat-host[data-active="true"] .chat-input').fill('hi')
  await page.locator('.chat-host[data-active="true"] .chat-send-circle').tap() // a phone: Enter is a new line
  await expect(page.locator('.chat-host[data-active="true"]')).toContainText('How can I help today?')
  await page.waitForTimeout(3000)
  expect(await hasDb(page)).toBe(false)
  // A reload with a hub slow to answer: nothing of the chat until it does.
  await page.unrouteAll({ behavior: 'ignoreErrors' })
  const slow = await liveHub(page, { threads: threads(), snapshotDelay: 2500 })
  slow.items.set('t_a', items)
  await page.reload()
  await page.waitForTimeout(1200)
  expect(await page.locator('.chat-host[data-active="true"]').filter({ hasText: 'THE-ANSWER' }).count()).toBe(0)
  expect(await hasDb(page)).toBe(false)
})

test('Settings: Clear saved chats on this device stays, and deletes what an earlier build kept', async ({ page }) => {
  await seedOldCopy(page)
  await liveHub(page, { threads: threads() })
  await page.goto('/')
  await expect(page.locator('#side .ph-row').first()).toBeVisible()
  await page.getByRole('button', { name: 'Settings', exact: true }).tap()
  await page.locator('.ph-setting[data-menu="settings"]').tap()
  await expect(page.locator('[data-modal="machines"]')).toBeVisible()
  await page.locator('[data-modal="machines"] [data-act="clear-cache"]').tap()
  await expect(page.locator('[data-modal="machines"]')).toContainText('Saved chats cleared on this device')
  expect(await hasDb(page)).toBe(false)
})
