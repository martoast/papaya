import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// The page opens on Home with the chat that was shown loaded behind it
// (live.js restore), never stealing what the person opened meanwhile (Sol on
// fix-flakes-b70ada1).

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 10_000 },
  { ...threadOf({ id: 't_b', name: 'Beta', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 20_000 },
]
const chat = (page, id) => page.locator(`.chat-host[data-chat-tab-id="chat:${id}"]`)
const row = (page, text) => page.locator('#side .nav-card', { hasText: text })

test.describe('desktop', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('a reload opens on Home with the last chat behind it; New chat before the hub\'s list arrives stays in front', async ({ page }) => {
    await page.goto('/healthz')
    await page.evaluate(() => localStorage.clear())
    const hub = await liveHub(page, { threads: threads(), linkedTerminal: false, hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
    await page.goto('/')
    await row(page, 'Alpha').click()
    await expect(page.locator('.home-host')).toBeHidden()

    // A plain reload: Home, Alpha loaded behind it.
    await page.reload()
    await expect(page.locator('.home-host')).toBeVisible()
    await expect(chat(page, 't_a')).toBeAttached()
    await page.waitForTimeout(800) // the restored page comes to the front on its own
    await expect(page.locator('.home-host')).toBeVisible()

    // The hub's list late; New chat pressed before it: the new chat stays.
    // Later than New chat's own wait for the list (3 s), so the chat opens
    // first and the restore comes after it.
    hub.shellDelay = 6000
    await page.reload()
    await page.locator('#side').getByRole('button', { name: 'New chat', exact: true }).click()
    await expect(page.locator('.chat-host[data-active="true"]')).toHaveAttribute('data-chat-tab-id', /chat:t_new/, { timeout: 8000 })
    await expect.poll(() => page.evaluate(() => document.querySelectorAll('#side .nav-card').length), { timeout: 10_000 }).toBeGreaterThan(1) // the list arrived
    await page.waitForTimeout(800) // the restore, had it run, would have taken over by now
    await expect(page.locator('.chat-host[data-active="true"]')).toHaveAttribute('data-chat-tab-id', /chat:t_new/)
    await expect(page.locator('.home-host')).toBeHidden()
  })
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('a reload with a remembered chat opens on the Home tab, the chat not over it', async ({ page }) => {
    await page.goto('/healthz')
    await page.evaluate(() => localStorage.clear())
    await liveHub(page, { threads: threads(), linkedTerminal: false, phoneTab: null, hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
    await page.goto('/')
    await page.getByRole('button', { name: 'Chats', exact: true }).click()
    await page.locator('.ph-pane[data-pane="chats"] .ph-row', { hasText: 'Alpha' }).click()
    await expect(page.locator('body')).toHaveAttribute('data-view', 'main')
    await expect(chat(page, 't_a')).toBeVisible()

    await page.reload()
    await expect(page.getByRole('button', { name: 'Home', exact: true })).toHaveAttribute('aria-current', 'page')
    await expect(page.locator('.ph-pane[data-pane="home"] section.home')).toBeVisible()
    await expect(chat(page, 't_a')).toBeAttached() // loaded behind
    await page.waitForTimeout(800) // the restored page comes forward on its own: still under the home
    await expect(page.locator('body')).toHaveAttribute('data-view', 'home')
    await expect(page.locator('.ph-pane[data-pane="home"] section.home')).toBeVisible()
  })
})
