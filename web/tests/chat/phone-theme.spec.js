import { test, expect } from '@playwright/test'
import { liveHub, threadOf, phonePlace } from './live-hub.js'

// The owner: "I have no way to change themes on mobile in the chats and
// terminals." One theme sheet (grabber, a swatch and a name per theme, the
// current one checked, a tap applies at once, Done or a drag closes it),
// reached from Settings › Appearance, the chat's settings sheet and the
// terminal page. It sets the owner's theme, which a chat follows.

const threads = () => [{ ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'devbox' }]
const sheet = (page) => page.getByRole('dialog', { name: 'Appearance' })
const themeNow = (page) => page.evaluate(() => document.documentElement.dataset.theme ?? null)

async function pick(page, name) {
  const s = sheet(page)
  await expect(s).toBeVisible()
  await expect(s.locator('.sheet-grabber')).toBeVisible()
  const row = s.locator(`.theme-row[data-theme="${name}"]`)
  await row.tap()
  await expect(row).toHaveAttribute('aria-checked', 'true')
  await expect.poll(() => themeNow(page), { timeout: 10_000 }).toBe(name)
  for (const r of (await s.locator('.theme-row').all()).slice(0, 4)) expect((await r.boundingBox()).height).toBeGreaterThanOrEqual(44)
  await s.getByRole('button', { name: 'Done', exact: true }).tap()
  await expect(sheet(page)).toHaveCount(0)
}

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

test('themes on a phone: from Settings, from a chat and from a terminal; each applies at once and stays', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    localStorage.clear()
    await fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'default' }) })
  })
  await liveHub(page, { threads: threads(), hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
  await page.goto('/')
  await expect(page.locator('.ph-row', { hasText: 'Alpha' })).toBeVisible()

  // 1. Settings › Appearance.
  await phonePlace(page, 'Settings')
  const catalog = []
  page.on('request', (req) => {
    const u = new URL(req.url())
    if (u.pathname.startsWith('/api/themes') || (u.pathname === '/api/theme' && u.searchParams.has('name'))) catalog.push(u.pathname)
  })
  await page.locator('.ph-setting[data-menu="themes"]').tap()
  await expect(sheet(page).locator('.theme-row').first()).toBeVisible()
  expect(catalog).toEqual(['/api/themes'])
  await expect(sheet(page).locator('.theme-row[aria-checked="true"]')).toHaveCount(1)
  await page.screenshot({ path: 'test-results/phone-theme/sheet-390.png' })
  await pick(page, 'night-reef')

  // 2. In a chat: the model control › Chat settings › Appearance.
  await page.getByRole('button', { name: 'Chats', exact: true }).tap()
  await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
  await page.locator('.chat-host[data-active="true"] .chat-model-btn').tap()
  await page.getByRole('dialog', { name: 'Chat settings' }).getByRole('button', { name: 'Appearance' }).tap()
  await pick(page, 'koi-pond')
  await expect.poll(() => page.evaluate(() => document.documentElement.dataset.backdrop ?? null), { timeout: 10_000 }).toBe('on')

  // 3. In a terminal: its Appearance button.
  await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap()
  await phonePlace(page, 'Terminals')
  await page.locator('.ph-new-term').tap()
  await page.selectOption('#modal-host', 'devbox-1')
  await page.locator('[data-act="connect"]').tap()
  await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
  const look = page.getByRole('button', { name: 'Appearance' })
  expect((await look.boundingBox()).width).toBeGreaterThanOrEqual(44)
  await look.tap()
  await pick(page, 'default')

  // It stays (saved as the owner's theme).
  await page.goto('/healthz')
  await page.evaluate(() => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'honu-lagoon' }) }))
  await page.goto('/')
  await expect.poll(() => themeNow(page), { timeout: 10_000 }).toBe('honu-lagoon')
  await page.evaluate(() => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'default' }) }))
})
