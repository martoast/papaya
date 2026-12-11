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
const place = (page, name) => page.locator('#side .nav-places').getByRole('button', { name, exact: true })
const shot = async (page, name) => process.env.NAV_SHOTS && (await page.waitForTimeout(400), await page.screenshot({ path: `test-results/nav-${name}.png` }))

test.describe('desktop', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('the places on top; Chats, Terminals and Settings are pages with addresses; a chat hides them', async ({ page }) => {
    await start(page)
    await expect(place(page, 'Home')).toBeVisible()
    const names = await page.locator('#side .nav-place').allInnerTexts()
    expect(names.map((n) => n.trim())).toEqual(expect.arrayContaining(['Home', 'Conductor', 'Chats', 'Terminals', 'Machines', 'Settings']))
    expect(names[0].trim()).toBe('Home')
    await expect(place(page, 'Home')).toHaveAttribute('aria-current', 'page')
    await expect(page.locator('.home-host')).toBeVisible()
    await shot(page, 'desk-home')

    await place(page, 'Chats').click()
    const chats = page.locator('.app-page-host .app-page[data-page="chats"]')
    await expect(chats).toBeVisible()
    await expect(page.locator('.home-host')).toBeHidden()
    await expect(place(page, 'Chats')).toHaveAttribute('aria-current', 'page')
    await expect(page).toHaveURL(/\/chats$/)
    await expect(chats.getByText('Alpha')).toBeVisible()
    await chats.getByRole('searchbox', { name: 'Search all chats' }).fill('bet')
    await expect(chats.getByText('Alpha')).toHaveCount(0)
    await expect(chats.getByText('Beta')).toBeVisible()
    await shot(page, 'desk-chats')

    // A chat opened from the page: the page goes, the address is the root.
    await chats.locator('.nav-card', { hasText: 'Beta' }).click()
    await expect(page.locator('.app-page-host')).toBeHidden()
    await expect(page.locator('.chat-host[data-active="true"]')).toBeVisible()
    await expect(page).toHaveURL(/\/$/)
    await expect(place(page, 'Chats')).not.toHaveAttribute('aria-current', 'page')

    await place(page, 'Terminals').click()
    const terms = page.locator('.app-page[data-page="terminals"]')
    await expect(terms).toBeVisible()
    await expect(page).toHaveURL(/\/terminals$/)
    await shot(page, 'desk-terminals')

    await place(page, 'Settings').click()
    const settings = page.locator('.app-page[data-page="settings"]')
    await expect(settings).toBeVisible()
    await expect(settings.locator('.app-setting[data-menu="themes"]')).toHaveText(/Appearance/)
    await expect(settings.locator('[data-menu="settings"]')).toHaveCount(0) // Machines is a place of its own
    await shot(page, 'desk-settings')

    // A reload comes back to the page.
    await page.reload()
    await expect(page.locator('.app-page[data-page="settings"]')).toBeVisible()
    await expect(place(page, 'Settings')).toHaveAttribute('aria-current', 'page')
    await expect(page.locator('.home-host')).toBeHidden()

    await place(page, 'Home').click()
    await expect(page.locator('.home-host')).toBeVisible()
    await expect(page.locator('.app-page-host')).toBeHidden()
    await expect(page).toHaveURL(/\/$/)
  })

  test('Conductor opens its chat; Machines opens its panel', async ({ page }) => {
    await start(page, { path: '/chats' })
    await expect(page.locator('.app-page[data-page="chats"]')).toBeVisible()
    await place(page, 'Conductor').click()
    await expect(page.locator('.app-page-host')).toBeHidden()
    await expect(place(page, 'Conductor')).toHaveAttribute('aria-current', 'page')
    await place(page, 'Machines').click()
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
    expect(names).toEqual(expect.arrayContaining(['Home', 'Conductor', 'Chats', 'Terminals', 'Machines', 'Settings']))
    await shot(page, 'phone-menu')

    await drawer.getByRole('button', { name: 'Terminals' }).tap()
    await expect(drawer).toBeHidden()
    await expect(page.locator('.ph[data-tab="terminals"]')).toBeVisible()
    await expect(page.locator('.ph-title-bar')).toHaveText('Terminals')
    await expect(page).toHaveURL(/\/terminals$/)

    await page.getByRole('button', { name: 'Menu', exact: true }).tap()
    await drawer.getByRole('button', { name: 'Settings' }).tap()
    await expect(page.locator('.ph-setting[data-menu="themes"]')).toBeVisible()
    await expect(page.locator('.ph-setting[data-menu="settings"]')).toHaveCount(0) // Machines: in the Menu
    await shot(page, 'phone-settings')

    await page.getByRole('button', { name: 'Chats', exact: true }).tap()
    await expect(page.locator('.ph[data-tab="chats"]')).toBeVisible()
    await expect(page).toHaveURL(/\/chats$/)

    await page.getByRole('button', { name: 'Menu', exact: true }).tap()
    await drawer.getByRole('button', { name: 'Machines' }).tap()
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
    await expect(page.locator('#side .nav-card', { hasText: 'Alpha' })).toBeVisible()
    await expect(page.locator('#side .nav-card', { hasText: 'Conductor' })).toHaveCount(0)
    await place(page, 'Chats').click()
    await expect(page.locator('.app-page[data-page="chats"]').getByText('Beta')).toBeVisible()
    await expect(page.locator('.app-page[data-page="chats"] .nav-card', { hasText: 'Conductor' })).toHaveCount(0)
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
    await expect(page.locator('.app-page[data-page="chats"]')).toBeVisible()
    await expect(page.locator('.app-page[data-page="settings"]')).toHaveCount(0)
    await expect(page).toHaveURL(/\/chats$/)
  })

  test('a chat open on a desktop, narrowed: the chat, not a page; widened again: the chat', async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 820 })
    await start(page)
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    await expect(page.locator('.chat-host[data-active="true"]')).toBeVisible()
    await page.setViewportSize({ width: 390, height: 844 })
    await expect(page.locator('body')).toHaveAttribute('data-view', 'main')
    await page.setViewportSize({ width: 1280, height: 820 })
    await expect(page.locator('.home-host')).toBeHidden()
    await expect(page.locator('.chat-host[data-active="true"]')).toBeVisible()
    await expect(page).toHaveURL(/\/$/)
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
