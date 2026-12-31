import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true, serviceWorkers: 'block' })

test.beforeEach(async ({ page }) => {
  await liveHub(page, { threads: [threadOf({ id: 't_a', name: 'Design' })], linkedTerminal: false })
  await page.addInitScript(() => localStorage.setItem('papaya.chat.mode', 'on'))
})

test('cold launch replaces an obsolete page once and keeps its destination', async ({ page }) => {
  let loads = 0
  await page.route('**/chats*', async (route) => {
    if (!route.request().isNavigationRequest() || ++loads > 1) return route.continue()
    const response = await route.fetch()
    const body = (await response.text()).replace(/src="\/assets\/index-[^"]+\.js"/, 'src="/assets/obsolete-entry.js"')
    await route.fulfill({ response, body })
  })
  await page.route('**/assets/obsolete-entry.js', (route) => route.fulfill({ status: 404 }))
  await page.goto('/chats', { waitUntil: 'commit' })
  await expect(page.locator('.ph-row', { hasText: 'Design' })).toBeVisible()
  expect(loads).toBe(2)
  expect(new URL(page.url()).search).toBe('')
  await expect(page.locator('#papaya-launch')).toHaveCount(0)
})

test('cold launch offers manual recovery after a persistent entry failure', async ({ page }) => {
  let loads = 0
  page.on('request', (req) => { if (req.isNavigationRequest()) loads++ })
  const block = (route) => route.fulfill({ status: 404 })
  await page.route('**/assets/index-*.js', block)
  await page.goto('/', { waitUntil: 'commit' })
  await expect(page.locator('#launch-retry')).toBeVisible()
  await expect(page.locator('#launch-status')).toContainText("couldn't finish")
  expect(loads).toBe(2)
  await page.unroute('**/assets/index-*.js', block)
  await page.locator('#launch-retry').tap()
  await expect(page.locator('.ph-head')).toBeVisible()
  expect(loads).toBe(3)
})

test('cold launch recovers a failed chat import and disarms after Home appears', async ({ page }) => {
  await page.route('**/assets/live-*.js', (route) => route.abort(), { times: 1 })
  await page.goto('/', { waitUntil: 'commit' })
  await expect(page.locator('.ph-head')).toBeVisible()
  expect(await page.evaluate(() => '__papayaLaunch' in window)).toBe(false)
})

test('cold launch recovers when the first connection hangs', async ({ page }) => {
  let attempts = 0
  await page.route('**/api/capabilities', (route) => {
    if (++attempts > 1) return route.fallback()
    // Leave the first request unanswered until navigation cancels it.
  })
  await page.goto('/', { waitUntil: 'commit' })
  await expect(page.locator('#launch-status')).toBeVisible()
  await expect(page.locator('.ph-head')).toBeVisible({ timeout: 20000 })
  expect(attempts).toBe(2)
})
