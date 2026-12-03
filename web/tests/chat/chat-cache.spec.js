import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

// A chat's last settled state kept in this browser (threadCache.js): a cold
// launch paints the chat that was shown from its copy before the hub answers;
// a withheld item is never kept; a deleted chat's copy goes.

const T0 = Date.now()
const threads = () => [{ ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'devbox' }]
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Hello there' }, updatedAt: T0 - 60_000 },
  { id: 's1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'assistant_message', status: 'completed', withheld: true, payload: { text: 'SECRET-WITHHELD' }, updatedAt: T0 - 59_000 },
  { id: 'a1', threadId: 't_a', runId: 'r_1', pos: 3, type: 'assistant_message', status: 'completed', payload: { text: 'CACHED-ANSWER' }, updatedAt: T0 - 58_000 },
]
const cached = (page) =>
  page.evaluate(
    () =>
      new Promise((resolve) => {
        const req = indexedDB.open('papaya-chat-cache', 1)
        req.onupgradeneeded = () => req.result.createObjectStore('threads', { keyPath: 'id' })
        req.onsuccess = () => {
          const g = req.result.transaction('threads').objectStore('threads').get('t_a')
          g.onsuccess = () => resolve(g.result ?? null)
          g.onerror = () => resolve(null)
        }
        req.onerror = () => resolve(null)
      }),
  )

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

test('a cold launch paints the chat from its copy before the hub answers; withheld items are not kept', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => {
    localStorage.clear()
    indexedDB.deleteDatabase('papaya-chat-cache')
  })
  const hub = await liveHub(page, { threads: threads() })
  hub.items.set('t_a', items)
  hub.runs.set('t_a', [{ id: 'r_1', status: 'completed', startedAt: T0 - 60_000, completedAt: T0 - 58_000 }])
  await page.goto('/')
  await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
  await expect(page.locator('.chat-host[data-active="true"]')).toContainText('CACHED-ANSWER')
  // Saved once it settles (1.5 s), without the withheld item.
  await expect.poll(() => cached(page).then((r) => r?.frame?.items?.map((i) => i.id) ?? null), { timeout: 6000 }).toEqual(['u1', 'a1'])

  // A hub that answers the thread only after 4 s: the copy shows it first.
  await page.unrouteAll({ behavior: 'ignoreErrors' })
  const slow = await liveHub(page, { threads: threads(), snapshotDelay: 4000 })
  slow.items.set('t_a', items)
  slow.runs.set('t_a', [{ id: 'r_1', status: 'completed', startedAt: T0 - 60_000, completedAt: T0 - 58_000 }])
  const t0 = Date.now()
  await page.reload()
  await expect(page.locator('.chat-host[data-active="true"]')).toContainText('CACHED-ANSWER', { timeout: 3000 })
  expect(Date.now() - t0).toBeLessThan(3000)
  await expect(page.locator('.chat-host[data-active="true"]')).not.toContainText('SECRET-WITHHELD')
})

test('a deleted chat\'s copy goes', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => {
    localStorage.clear()
    indexedDB.deleteDatabase('papaya-chat-cache')
  })
  const hub = await liveHub(page, { threads: threads() })
  hub.items.set('t_a', items)
  hub.runs.set('t_a', [{ id: 'r_1', status: 'completed', startedAt: T0 - 60_000, completedAt: T0 - 58_000 }])
  await page.goto('/')
  await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
  await expect.poll(() => cached(page).then((r) => !!r), { timeout: 6000 }).toBe(true)
  hub.finishDelete('t_a')
  await expect.poll(() => cached(page).then((r) => !!r), { timeout: 6000 }).toBe(false)
})

async function savedAlpha(page) {
  await page.goto('/healthz')
  await page.evaluate(() => {
    localStorage.clear()
    indexedDB.deleteDatabase('papaya-chat-cache')
  })
  const hub = await liveHub(page, { threads: threads() })
  hub.items.set('t_a', items)
  hub.runs.set('t_a', [{ id: 'r_1', status: 'completed', startedAt: T0 - 60_000, completedAt: T0 - 58_000 }])
  await page.goto('/')
  await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
  await expect.poll(() => cached(page).then((r) => !!r), { timeout: 6000 }).toBe(true)
  return hub
}

test('Settings: Clear saved chats on this device', async ({ page }) => {
  await savedAlpha(page)
  await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap()
  await page.getByRole('button', { name: 'Settings', exact: true }).tap()
  await page.locator('.ph-setting[data-menu="clear-cache"]').tap()
  await expect(page.locator('.ph-toast')).toContainText('Saved chats cleared on this device')
  await expect.poll(() => cached(page).then((r) => !!r), { timeout: 4000 }).toBe(false)
})

test('another login on this browser (the hello says so): the copies go', async ({ page }) => {
  await savedAlpha(page)
  await page.unrouteAll({ behavior: 'ignoreErrors' })
  await liveHub(page, { threads: threads(), hello: { ...HELLO, login: 'someone.else@example.com' } })
  await page.reload()
  await expect.poll(() => cached(page).then((r) => !!r), { timeout: 6000 }).toBe(false)
})

test('a paused hello (login empty) clears nothing, whoever the threads name', async ({ page }) => {
  await savedAlpha(page)
  await page.unrouteAll({ behavior: 'ignoreErrors' })
  await liveHub(page, { threads: [{ ...threads()[0], owner: 'someone.else@example.com' }], hello: { ...HELLO, login: '', nodeRole: '', approval: 'paused' } })
  await page.reload()
  await page.waitForTimeout(1500)
  expect(await cached(page).then((r) => !!r)).toBe(true)
})

test('an older hub (no login in the hello): another owner of the threads clears the copies', async ({ page }) => {
  await savedAlpha(page)
  await page.unrouteAll({ behavior: 'ignoreErrors' })
  const { login: _l, nodeRole: _r, ...older } = HELLO
  await liveHub(page, { threads: [{ ...threads()[0], owner: 'someone.else@example.com' }], hello: older })
  await page.reload()
  await expect.poll(() => cached(page).then((r) => !!r), { timeout: 6000 }).toBe(false)
})

test('this device no longer enrolled (a hello that says enrol): the copies go', async ({ page }) => {
  const hub = await savedAlpha(page)
  hub.sendHello({ approveHere: false, approval: 'enrol' })
  await expect.poll(() => cached(page).then((r) => !!r), { timeout: 6000 }).toBe(false)
})
