import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Never a machine key on the page: a thread whose machine is only its key
// (no machineName), on a machine that is offline, shows no "node:" anywhere:
// the sidebar, the header, the empty chat, the offline banner, the tab title.

const KEY = 'node:nEXAMPLEKEY01'
const threads = () => [
  { ...threadOf({ id: 't_k', name: 'Keyed', machine: KEY }), offline: true },
  { ...threadOf({ id: 't_n', name: 'Named', machine: KEY }), machineName: 'devbox' },
]

for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
  test(`no machine key anywhere at ${viewport.width} px`, async ({ page }) => {
    await page.setViewportSize(viewport)
    await liveHub(page, { threads: threads(), machines: [{ name: KEY, online: false }] })
    await page.goto('/')
    await expect(page.locator('#side .nav-card, #side .ph-row', { hasText: 'Keyed' })).toBeVisible()
    await page.locator('#side .nav-card, #side .ph-row', { hasText: 'Keyed' }).click()
    const view = page.locator('.chat-host[data-chat-tab-id="chat:t_k"]')
    await expect(view).toBeVisible()
    await expect(view.getByText(/is offline\. Messages wait until it is back\./)).toBeVisible()
    await expect(view.getByText('The machine is offline. Messages wait until it is back.')).toBeVisible()
    const text = await page.evaluate(() => document.body.innerText + ' ' + document.title + ' ' + [...document.querySelectorAll('[title],[aria-label],[data-tip]')].map((e) => `${e.getAttribute('title') ?? ''} ${e.getAttribute('aria-label') ?? ''} ${e.getAttribute('data-tip') ?? ''}`).join(' '))
    expect(text).not.toContain('node:')
    // The named one says its name.
    if (viewport.width > 767) await expect(page.locator('#side .nav-card', { hasText: 'Named' })).toContainText('devbox')
  })
}
