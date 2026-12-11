import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// The app's navigation (appNav.js; Alex, 2026-12-11): one list of places.
// A desktop's sidebar has them on top (Home, Conductor, Chats, Terminals,
// Machines, Accounts, Team, Settings, as this person may see them); Chats,
// Terminals and Settings are pages over the main area with their own
// addresses. A phone's bar is short: Home, Chats, the Conductor and Menu,
// which opens every place in a drawer.

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 10_000 },
  { ...threadOf({ id: 't_b', name: 'Beta', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 20_000 },
  { ...threadOf({ id: 't_c', name: 'Conductor', machine: 'node:a' }), conductor: true, machineName: 'devbox', updatedAt: T0 - 30_000 },
]
const homeView = { at: T0, conductorId: 't_c', brief: null, needs: [], moving: [], stuck: [], done: [] }

async function start(page, { path = '/', phoneTab = null } = {}) {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const hub = await liveHub(page, { threads: threads(), linkedTerminal: false, home: homeView, phoneTab })
  await page.goto(path)
  return hub
}
const place = (page, name) => page.locator(`#rail .rail-place[data-place="${name.toLowerCase()}"]`)
const shot = async (page, name) => process.env.NAV_SHOTS && (await page.waitForTimeout(400), await page.screenshot({ path: `test-results/nav-${name}.png` }))

test.describe('desktop', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('the rail is always there; Chats has its list beside it; Home and Settings have none', async ({ page }) => {
    await start(page)
    await expect(place(page, 'Home')).toBeVisible()
    const names = (await page.locator('#rail .rail-place[data-place]').allInnerTexts()).map((n) => n.trim())
    expect(names.slice(0, 4)).toEqual(['Home', 'Conductor', 'Chats', 'Terminals'])
    expect(names[4]).toBe('Settings')
    expect(names).not.toContain('Machines') // in Settings
    await expect(place(page, 'Home')).toHaveAttribute('aria-current', 'page')
    await expect(page.locator('.home-host')).toBeVisible()
    await expect(page.locator('#side')).toBeHidden() // Home: no list
    await shot(page, 'desk-home')

    // Chats: the chat list beside the rail, nothing open yet.
    await place(page, 'Chats').click()
    await expect(page.locator('#side')).toBeVisible()
    await expect(page.locator('#side .nav-app')).toHaveText('Chats')
    await place(page, 'Chats').click()
    await expect(page.locator('#side .nav-card', { hasText: 'Alpha' })).toBeVisible()
    await expect(page.locator('.app-page[data-page="chats"]')).toContainText('No chat open')
    await expect(page).toHaveURL(/\/chats$/)
    await page.locator('#side .nav-card', { hasText: 'Beta' }).click()
    await expect(page.locator('.chat-host[data-active="true"]')).toBeVisible()
    await expect(page.locator('.app-page-host')).toBeHidden()
    await expect(place(page, 'Chats')).toHaveAttribute('aria-current', 'page')
    await expect(page).toHaveURL(/\/chats$/)
    await expect(page.locator('#rail')).toBeVisible()
    await shot(page, 'desk-chat')

    // Terminals: its own list.
    await place(page, 'Terminals').click()
    await expect(page.locator('#side [data-list="terminals"]')).toBeVisible()
    await expect(page.locator('#side .nav-card')).toHaveCount(0)
    await expect(page).toHaveURL(/\/terminals$/)
    await shot(page, 'desk-terminals')

    // Settings: a page, no list.
    await place(page, 'Settings').click()
    const settings = page.locator('.app-page[data-page="settings"]')
    await expect(settings).toBeVisible()
    await expect(page.locator('#side')).toBeHidden()
    await expect(settings.locator('.app-setting[data-menu="themes"]')).toHaveText(/Appearance/)
    await shot(page, 'desk-settings')

    // Back to Chats: the chat that was open, with its list.
    await place(page, 'Chats').click()
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toBeVisible()
    await expect(page.locator('.app-page-host')).toBeHidden()

    // A reload on Settings comes back to it.
    await place(page, 'Settings').click()
    await page.reload()
    await expect(page.locator('.app-page[data-page="settings"]')).toBeVisible()
    await expect(place(page, 'Settings')).toHaveAttribute('aria-current', 'page')

    await place(page, 'Home').click()
    await expect(page.locator('.home-host')).toBeVisible()
    await expect(page).toHaveURL(/\/$/)
  })

  test('Conductor opens its chat with no list; Machines opens from Settings', async ({ page }) => {
    await start(page, { path: '/chats' })
    await expect(page.locator('#side')).toBeVisible()
    await place(page, 'Conductor').click()
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_c"]')).toBeVisible()
    await expect(page.locator('#side')).toBeHidden()
    await expect(place(page, 'Conductor')).toHaveAttribute('aria-current', 'page')
    await place(page, 'Settings').click()
    const settings = page.locator('.app-page[data-page="settings"]')
    await expect(settings.locator('.app-setting')).toContainText(['Hey Jarvis', 'Machines', 'Team', 'Appearance'])
    await settings.locator('.app-setting[data-menu="settings"]').click()
    await expect(page.locator('[data-modal="machines"]')).toBeVisible()
  })
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('a short bar: Home, Chats, Conductor, Menu; the Menu holds every place', async ({ page }) => {
    await start(page)
    const bar = page.locator('.ph-tabbar .ph-tab')
    await expect(bar).toHaveCount(4)
    expect(await bar.evaluateAll((els) => els.map((e) => e.getAttribute('aria-label')))).toEqual(['Home', 'Chats', 'Conductor', 'Menu'])
    await expect(page.getByRole('button', { name: 'Home', exact: true })).toHaveAttribute('aria-current', 'page')
    await shot(page, 'phone-home')

    await page.getByRole('button', { name: 'Menu', exact: true }).tap()
    const drawer = page.getByRole('navigation', { name: 'Menu' })
    await expect(drawer).toBeVisible()
    const names = (await drawer.locator('.ph-drawer-item').allInnerTexts()).map((n) => n.trim())
    expect(names).toEqual(['Home', 'Conductor', 'Chats', 'Terminals', 'Settings'])
    await shot(page, 'phone-menu')

    await drawer.getByRole('button', { name: 'Terminals' }).tap()
    await expect(drawer).toBeHidden()
    await expect(page.locator('.ph[data-tab="terminals"]')).toBeVisible()
    await expect(page.locator('.ph-title-bar')).toHaveText('Terminals')
    await expect(page).toHaveURL(/\/terminals$/)

    await page.getByRole('button', { name: 'Menu', exact: true }).tap()
    await drawer.getByRole('button', { name: 'Settings' }).tap()
    await expect(page.locator('.ph-setting[data-menu="themes"]')).toBeVisible()
    await expect(page.locator('.ph-setting[data-menu="settings"]')).toBeVisible() // Machines: in Settings
    await shot(page, 'phone-settings')

    await page.getByRole('button', { name: 'Chats', exact: true }).tap()
    await expect(page.locator('.ph[data-tab="chats"]')).toBeVisible()
    await expect(page).toHaveURL(/\/chats$/)

    await page.getByRole('button', { name: 'Menu', exact: true }).tap()
    await drawer.getByRole('button', { name: 'Settings' }).tap()
    await page.locator('.ph-setting[data-menu="settings"]').tap()
    await expect(page.locator('[data-modal="machines"]')).toBeVisible()
  })

  test('the Conductor in the bar opens its chat; a reload on /chats opens on Chats', async ({ page }) => {
    await start(page, { path: '/chats' })
    await expect(page.locator('.ph[data-tab="chats"]')).toBeVisible()
    await page.locator('.ph-tab[data-tab="conductor"]').tap()
    await expect(page.locator('body')).toHaveAttribute('data-view', 'main')
    await expect(page.locator('.chat-host[data-active="true"] .chat-title, .chat-host[data-active="true"]').first()).toBeVisible()
  })
})

test.describe('desktop, the Conductor', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test("the Conductor's chat is not in the chat lists; it is the Conductor place", async ({ page }) => {
    await start(page)
    await place(page, 'Chats').click()
    await expect(page.locator('#side .nav-card', { hasText: 'Alpha' })).toBeVisible()
    await expect(page.locator('#side .nav-card', { hasText: 'Conductor' })).toHaveCount(0)
    await place(page, 'Chats').click()
    await expect(page.locator('#side .nav-card', { hasText: 'Beta' })).toBeVisible()
    await expect(page.locator('#side .nav-card', { hasText: 'Conductor' })).toHaveCount(0)
  })
})

// One page state for both layouts (Sol): the same page across the phone
// breakpoint, both ways, with a remembered chat behind it.
test.describe('across the breakpoint', () => {
  const remember = (page) => page.addInitScript(() => localStorage.setItem('papaya.chat.selected.v1', 't_a'))

  test('a phone on /settings, widened: the Settings page, the remembered chat inert behind it', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await remember(page)
    await start(page, { path: '/settings' })
    await expect(page.locator('.ph[data-tab="settings"]')).toBeVisible()
    await page.setViewportSize({ width: 1280, height: 820 })
    await expect(page.locator('.app-page[data-page="settings"]')).toBeVisible()
    await expect(place(page, 'Settings')).toHaveAttribute('aria-current', 'page')
    await expect(page).toHaveURL(/\/settings$/)
    for (const el of await page.locator('#stack > .chat-host').all()) await expect(el).toHaveJSProperty('inert', true)
  })

  test('Settings on a desktop, narrowed, Chats picked, widened: Chats, not the old Settings', async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 820 })
    await remember(page)
    await start(page)
    await place(page, 'Settings').click()
    await expect(page.locator('.app-page[data-page="settings"]')).toBeVisible()
    await page.setViewportSize({ width: 390, height: 844 })
    await expect(page.locator('.ph[data-tab="settings"]')).toBeVisible()
    await page.locator('.ph-tab[data-tab="chats"]').click()
    await expect(page).toHaveURL(/\/chats$/)
    await page.setViewportSize({ width: 1280, height: 820 })
    await expect(page.locator('#side .nav-app')).toHaveText('Chats')
    await expect(page.locator('.app-page[data-page="settings"]')).toHaveCount(0)
    await expect(page).toHaveURL(/\/chats$/)
  })

  test('a chat open on a desktop, narrowed: the chat, not a page; widened again: the chat', async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 820 })
    await start(page)
    await place(page, 'Chats').click()
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    await expect(page.locator('.chat-host[data-active="true"]')).toBeVisible()
    await page.setViewportSize({ width: 390, height: 844 })
    await expect(page.locator('body')).toHaveAttribute('data-view', 'main')
    await page.setViewportSize({ width: 1280, height: 820 })
    await expect(page.locator('.home-host')).toBeHidden()
    await expect(page.locator('.chat-host[data-active="true"]')).toBeVisible()
    await expect(page).toHaveURL(/\/chats$/)
  })
})

test.describe('phone Back', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('Chats, a chat, Back: Chats, its address; a reload comes back to Chats', async ({ page }) => {
    await start(page)
    await page.locator('.ph-tab[data-tab="chats"]').click()
    await page.locator('.ph-row', { hasText: 'Alpha' }).click()
    await expect(page.locator('body')).toHaveAttribute('data-view', 'main')
    await expect(page).toHaveURL(/\/$/)
    await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).click()
    await expect(page.locator('.ph[data-tab="chats"]')).toBeVisible()
    await expect(page).toHaveURL(/\/chats$/)
    await page.reload()
    await expect(page.locator('.ph[data-tab="chats"]')).toBeVisible()
  })
})

// The chat behind a page goes (the shell drops it): its replacement goes
// behind the page too; the page stays, with its address (Sol on b9a7e3a).
test.describe('a chat dropped behind a page', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('Settings stays at /settings; the replacement is inert behind it', async ({ page }) => {
    const hub = await start(page)
    await place(page, 'Chats').click()
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toBeVisible()
    await place(page, 'Settings').click()
    await expect(page.locator('.app-page[data-page="settings"]')).toBeVisible()
    hub.dropFromShell('t_a')
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toHaveCount(0)
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toHaveCount(1)
    await page.waitForTimeout(300)
    await expect(page.locator('.app-page[data-page="settings"]')).toBeVisible()
    await expect(place(page, 'Settings')).toHaveAttribute('aria-current', 'page')
    await expect(page).toHaveURL(/\/settings$/)
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toHaveJSProperty('inert', true)
  })

  test('Home stays when the chat behind it goes', async ({ page }) => {
    const hub = await start(page)
    await place(page, 'Chats').click()
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    await place(page, 'Home').click()
    await expect(page.locator('.home-host')).toBeVisible()
    hub.dropFromShell('t_a')
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toHaveCount(0)
    await page.waitForTimeout(300)
    await expect(page.locator('.home-host')).toBeVisible()
    await expect(page).toHaveURL(/\/$/)
  })
})

// A theme is the whole app's (Alex): its scene shows through Home, the rail,
// the lists and the Settings page as it does through a chat.
test.describe('a theme on every page', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('a scene picked in Settings shows through Home, the rail, Settings and Chats', async ({ page }) => {
    await start(page)
    await place(page, 'Settings').click()
    await page.locator('.app-setting[data-menu="themes"]').click()
    const card = page.getByText('Koi Pond').first()
    await card.waitFor({ timeout: 10_000 })
    await card.click()
    await page.getByRole('button', { name: 'Done', exact: true }).click()
    await expect.poll(() => page.evaluate(() => document.documentElement.dataset.backdrop ?? null), { timeout: 10_000 }).toBe('on')
    const alpha = (sel) =>
      page.evaluate((s) => {
        const c = getComputedStyle(document.querySelector(s)).backgroundColor
        const m = /rgba?\(([^)]+)\)/.exec(c) || /color\(srgb ([^)]+)\)/.exec(c)
        const parts = m ? m[1].split(/[ ,/]+/).filter(Boolean) : []
        return parts.length === 4 ? Number(parts[3]) : 1
      }, sel)
    await expect(page.locator('.app-page[data-page="settings"]')).toBeVisible()
    expect(await alpha('.app-page-host')).toBeLessThan(1)
    expect(await alpha('#rail')).toBeLessThan(1)
    await shot(page, 'theme-settings')
    await place(page, 'Home').click()
    await expect(page.locator('.home-host')).toBeVisible()
    expect(await alpha('.home-host')).toBeLessThan(1)
    await shot(page, 'theme-home')
    await place(page, 'Chats').click()
    expect(await alpha('.side')).toBeLessThan(1)
    await shot(page, 'theme-chats')
  })
})

test.describe('nothing shows through Home', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('the chat behind Home or Settings is hidden, not seen through', async ({ page }) => {
    await start(page)
    await place(page, 'Chats').click()
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    const chat = page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')
    await expect(chat).toBeVisible()
    await place(page, 'Home').click()
    await expect(chat).toBeHidden()
    await place(page, 'Settings').click()
    await expect(chat).toBeHidden()
    await place(page, 'Chats').click()
    await expect(chat).toBeVisible()
  })
})
