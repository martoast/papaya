import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// "Waiting on you" (WaitingView.jsx): where Home is, its entry opens Home
// (the same items as full cards); the sheet's Done closes it (Alex,
// 2026-12-10: on desktop the sheet was "really bad" and Done did nothing:
// the drag handle captured the press).

const T0 = Date.now()
const waiting = { items: [{ id: 'decision:1', kind: 'decision', chatId: 't_a', chatName: 'Boxly', title: 'Boxly: real size of the L box?', context: 'Which is it?', options: [{ label: 'L is 67x42x40' }, { label: 'L is 52x42x40' }], at: T0 - 1000 }] }
async function start(page, phoneTab) {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  // Home lists what waits as the waiting list does (one list on the hub).
  const home = { at: T0, conductorId: '', brief: null, needs: waiting.items, moving: [], stuck: [], done: [] }
  await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Boxly', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 }], linkedTerminal: false, phoneTab, home })
  await page.route('**/api/chat/waiting', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(waiting) }))
  await page.goto('/')
}

test.describe('desktop', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('the entry opens Home, not a sheet', async ({ page }) => {
    await start(page)
    await page.locator('#side .nav-card', { hasText: 'Boxly' }).click()
    await expect(page.locator('.home-host')).toBeHidden()
    await page.locator('.waiting-entry').click()
    await expect(page.locator('.home-host')).toBeVisible()
    await expect(page.locator('[role="dialog"]')).toHaveCount(0)
    // What the entry counted is there, answerable.
    await expect(page.locator('.home-host section.home').getByText('Boxly: real size of the L box?')).toBeVisible()
    await expect(page.locator('.home-host section.home').getByRole('button', { name: 'L is 67x42x40' })).toBeVisible()
  })
})

test.describe('desktop, an old ask', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('an ask days old, the only item, is reachable from the entry (folded on Home, one tap away)', async ({ page }) => {
    const old = { id: 'asked:t_a', kind: 'asked', chatId: 't_a', chatName: 'Boxly', title: 'Boxly asked you something in its reply', context: 'Which box size, L or XL?', options: [], at: T0 - 80 * 3_600_000 }
    await page.goto('/healthz')
    await page.evaluate(() => localStorage.clear())
    await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Boxly', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 }], linkedTerminal: false,
      home: { at: T0, conductorId: '', brief: null, needs: [old], moving: [], stuck: [], done: [] } })
    await page.route('**/api/chat/waiting', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ items: [old] }) }))
    await page.goto('/')
    await page.locator('#side .nav-card', { hasText: 'Boxly' }).click()
    await expect(page.locator('.waiting-entry-count')).toHaveText('1')
    await page.locator('.waiting-entry').click()
    const home = page.locator('.home-host section.home')
    await expect(home.locator('.home-count')).toHaveText('1')
    await home.getByRole('button', { name: 'Show 1 older ask' }).click()
    await expect(home.getByText('Which box size, L or XL?')).toBeVisible()
  })
})

test.describe('desktop, many recent and an old ask', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('"Show 1 older ask" shows it even behind six recent items', async ({ page }) => {
    const recent = Array.from({ length: 6 }, (_, i) => ({ id: `decision:${i + 1}`, kind: 'decision', chatId: 't_a', chatName: 'Boxly', title: `Recent decision ${i + 1}`, context: '', options: [{ label: 'Yes' }], at: T0 - 1000 * (i + 1) }))
    const old = { id: 'asked:t_a', kind: 'asked', chatId: 't_a', chatName: 'Boxly', title: 'Boxly asked you something in its reply', context: 'Which box size, L or XL?', options: [], at: T0 - 80 * 3_600_000 }
    await page.goto('/healthz')
    await page.evaluate(() => localStorage.clear())
    await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Boxly', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 }], linkedTerminal: false,
      home: { at: T0, conductorId: '', brief: null, needs: [...recent, old], moving: [], stuck: [], done: [] } })
    await page.goto('/')
    const home = page.locator('.home-host section.home')
    await expect(home.locator('.home-count')).toHaveText('7')
    await expect(home.getByText('Which box size, L or XL?')).toHaveCount(0)
    await home.getByRole('button', { name: 'Show 1 older ask' }).click()
    await expect(home.getByText('Which box size, L or XL?')).toBeVisible()
    await expect(home.getByText('Recent decision 6')).toBeVisible()
  })
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('the entry on the Chats screen goes to the Home tab', async ({ page }) => {
    await start(page, 'chats')
    await page.locator('.waiting-entry').click()
    await expect(page.getByRole('button', { name: 'Home', exact: true })).toHaveAttribute('aria-current', 'page')
    await expect(page.locator('[role="dialog"]')).toHaveCount(0)
    await expect(page.locator('.ph-pane[data-pane="home"] section.home').getByText('Boxly: real size of the L box?')).toBeVisible()
  })
})

test('the sheet (where there is no Home) closes with Done', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 820 })
  await page.goto('/?chat-fixture=01-plain-answer&chat-realtime=0&chat-waiting=decisions')
  const sheet = page.locator('[role="dialog"]')
  await expect(sheet).toBeVisible()
  await sheet.getByRole('button', { name: 'Done' }).click()
  await expect(sheet).toHaveCount(0)
})
