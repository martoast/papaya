import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// The composer with the keyboard up on a phone (18-mobile 18.5, audit D3).
// Chromium has no on-screen keyboard: it is stood in for the way keypad.js
// meets one: the page pinned to a shorter visible viewport (here the window
// shrinks by 336 px) with html.kb-open and --vvh set. The composer sits on
// the keys without the home-indicator inset; a pinned approval caps itself
// so it never crosses the header; a tap on the feed puts the keyboard away.

const T0 = Date.now()
const LONG = 'Please look through the deploy scripts in this folder and tell me which ones still point at the old server. '.repeat(3)
const threads = () => [{ ...threadOf({ id: 't_a', name: 'Rate limit', machine: 'node:a', status: 'waiting', cwd: '/home/dev/projects/harbor-api' }), machineName: 'devbox', pendingKind: 'approval' }]
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Add a rate limit to the search endpoint.' }, updatedAt: T0 - 90_000 },
  { id: 'ap1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'approval', status: 'waiting', payload: { requestId: 'q_1', kind: 'command', title: 'Run a command', detail: 'php artisan migrate --force && php artisan cache:clear && php artisan config:cache && php artisan route:cache', options: [{ id: 'allow', label: 'Allow' }, { id: 'deny', label: 'Deny' }] }, updatedAt: T0 - 60_000 },
]
const request = { id: 'q_1', threadId: 't_a', runId: 'r_1', itemId: 'ap1', kind: 'command', status: 'pending', payload: items[1].payload, createdAt: T0 - 60_000 }

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

test('keyboard up: the composer on the keys, the pinned card capped under the header, a tap on the feed puts the keyboard away', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads() })
  hub.items.set('t_a', items)
  hub.requests.set('t_a', [request])
  hub.runs.set('t_a', [{ id: 'r_1', status: 'running', startedAt: T0 - 90_000 }])
  await page.goto('/')
  await page.locator('.ph-row', { hasText: 'Rate limit' }).tap()
  const view = page.locator('.chat-host[data-active="true"]')
  await expect(view.locator('.chat-banner-request')).toBeVisible()
  const field = view.locator('[data-composer]')
  await field.tap()
  await field.fill(LONG)
  // The keyboard: 336 px of the screen.
  await page.setViewportSize({ width: 390, height: 844 - 336 })
  // After the resize has settled (keypad.js re-reads the viewport on it and,
  // with no real keyboard here, would clear kb-open again).
  await page.waitForTimeout(400)
  await page.evaluate(() => {
    document.documentElement.classList.add('kb-open')
    document.documentElement.style.setProperty('--vvh', `${innerHeight}px`)
  })
  await page.waitForTimeout(100)
  const vh = 844 - 336
  const area = await view.locator('.chat-composer-area').boundingBox()
  expect(Math.round(area.y + area.height)).toBeLessThanOrEqual(vh)
  expect(await view.locator('.chat-composer-area').evaluate((e) => getComputedStyle(e).paddingBottom)).toBe('6px')
  const header = await view.locator('.chat-header').boundingBox()
  const banners = await view.locator('.chat-banners').boundingBox()
  expect(banners.height).toBeLessThanOrEqual(Math.ceil(vh * 0.32) + 1)
  expect(banners.y).toBeGreaterThanOrEqual(header.y + header.height - 1)
  await page.screenshot({ path: 'test-results/phone-keyboard/keyboard-up-390.png' })
  // A tap on the feed: the keyboard goes.
  await expect(field).toBeFocused()
  const feed = await view.locator('.chat-scroll').boundingBox()
  await page.touchscreen.tap(feed.x + 30, feed.y + 20)
  await expect(field).not.toBeFocused()
})
