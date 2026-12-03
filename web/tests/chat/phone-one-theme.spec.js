import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// The owner, on his iPhone home-screen app:
// (1) "the top bar where the notch is stays with the OLD theme": theme-color
//     follows every change, and the page behind the status bar is the theme;
// (2) "changing the theme from the main Settings only applies it to the chat
//     I have on": on a phone with chat on there is one theme, the owner's.
//     Settings, a chat and a terminal all set it; the home, an open chat, a
//     kept-alive chat and a terminal (even one with a theme of its own) all
//     wear it at once.

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 10_000 },
  { ...threadOf({ id: 't_b', name: 'Beta', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 20_000 },
]
const SURFACE = { 'koi-pond': '#0e4a47', synthwave: '#0b0420', aurora: '#08122b' }
const rgb = (hex) => `rgb(${parseInt(hex.slice(1, 3), 16)}, ${parseInt(hex.slice(3, 5), 16)}, ${parseInt(hex.slice(5, 7), 16)})`

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

async function pickIn(page, name) {
  const sheet = page.getByRole('dialog', { name: 'Appearance' })
  await expect(sheet).toBeVisible()
  await sheet.locator(`.theme-row[data-theme="${name}"]`).tap()
  await expect(sheet.locator(`.theme-row[data-theme="${name}"]`)).toHaveAttribute('aria-checked', 'true')
  await sheet.getByRole('button', { name: 'Done' }).tap()
  await expect(sheet).toHaveCount(0)
}

/** The page wears `name`: its tokens, theme-color, and the html behind the status bar. */
async function wears(page, name) {
  await expect.poll(() => page.evaluate(() => document.documentElement.dataset.theme)).toBe(name)
  const r = await page.evaluate(() => ({
    meta: document.querySelector('meta[name="theme-color"]').getAttribute('content'),
    token: getComputedStyle(document.documentElement).getPropertyValue('--color-surface-0').trim(),
    html: getComputedStyle(document.documentElement).backgroundColor,
  }))
  expect(r.meta.toLowerCase()).toBe(SURFACE[name])
  expect(r.token.toLowerCase()).toBe(SURFACE[name])
  expect(r.html).toBe(rgb(SURFACE[name]))
}

test('one theme on a phone: picked in Settings, a chat or a terminal, worn by the home, open and kept-alive chats and terminals; theme-color follows', async ({ page }) => {
  test.setTimeout(120_000)
  await liveHub(page, { threads: threads(), linkedTerminal: false, hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
  await page.goto('/healthz')
  await page.evaluate(() => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'default' }) }))
  try {
    await page.goto('/')
    const back = () => page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap()
    // Alpha kept alive, Beta open last, and a terminal with a theme of its own.
    await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
    await back()
    await page.locator('.ph-row', { hasText: 'Beta' }).tap()
    await back()
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-new-term').tap()
    await page.selectOption('#modal-host', 'devbox-1')
    await page.locator('[data-act="connect"]').tap()
    await page.locator('.term-host[data-active="true"]').waitFor()
    await page.evaluate(async () => {
      const sessions = await fetch('/api/sessions').then((r) => r.json())
      for (const s of sessions) await fetch(`/api/sessions/${s.id}`, { method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ theme: 'ember' }) })
    })
    await page.locator('.side-back').tap()

    // (a) From Settings on the home.
    await page.getByRole('button', { name: 'Settings', exact: true }).tap()
    await page.locator('.ph-setting[data-menu="themes"]').tap()
    await pickIn(page, 'koi-pond')
    await wears(page, 'koi-pond')
    expect(await page.locator('#side').evaluate((e) => getComputedStyle(e).backgroundColor)).toBe(rgb(SURFACE['koi-pond']))
    await page.getByRole('button', { name: 'Chats', exact: true }).tap()
    for (const name of ['Beta', 'Alpha']) {
      await page.locator('.ph-row', { hasText: name }).tap()
      await wears(page, 'koi-pond')
      await back()
    }
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-term-row').first().tap()
    await page.locator('.term-host[data-active="true"]').waitFor()
    await page.waitForTimeout(300)
    await wears(page, 'koi-pond') // the terminal's own "ember" does not win
    await page.locator('.side-back').tap()

    // (b) From a chat.
    await page.getByRole('button', { name: 'Chats', exact: true }).tap()
    await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
    await page.locator('.chat-host[data-active="true"] .chat-model-btn').tap()
    await page.getByRole('dialog', { name: 'Chat settings' }).getByRole('button', { name: /Appearance/ }).tap()
    await pickIn(page, 'synthwave')
    await wears(page, 'synthwave')
    await back()
    await wears(page, 'synthwave')
    await page.locator('.ph-row', { hasText: 'Beta' }).tap()
    await wears(page, 'synthwave')
    await back()

    // (c) From a terminal.
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-term-row').first().tap()
    await page.locator('.term-host[data-active="true"]').waitFor()
    await page.locator('.side-theme').tap()
    await pickIn(page, 'aurora')
    await wears(page, 'aurora')
    await page.locator('.side-back').tap()
    await wears(page, 'aurora')
    await page.getByRole('button', { name: 'Chats', exact: true }).tap()
    await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
    await wears(page, 'aurora')
  } finally {
    await page.evaluate(async () => {
      await fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'default' }) })
      const sessions = await fetch('/api/sessions').then((r) => r.json())
      await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    })
  }
})
