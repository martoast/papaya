import { test, expect } from '@playwright/test'
import { liveHub, deskPlace } from './live-hub.js'

// A chat's own terminal (termPane.js, tab.js; 17-layout.md 17.7), against a
// stand-in of the hub's POST /api/sessions {thread} (live-hub.js), which
// starts a real terminal on the dev server's test machine. The chat header's
// Terminal button calls the tab's toggle; here the tab's event stands in for
// the button (the header is drawn on the header branch).

const chat = (page, id) => page.locator(`.chat-host[data-chat-tab-id="chat:${id}"]`)
const toggle = (page, id) => chat(page, id).locator('.chat-shell').dispatchEvent('papaya:chat-terminal')

async function clean(page) {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
  })
}

test.beforeEach(async ({ page }) => clean(page))

test('desktop: the terminal opens as a 280 px drawer at the bottom of the chat, on the chat\'s machine and folder; resized and remembered; hidden and shown; closed', async ({ page }) => {
  const hub = await liveHub(page)
  await page.goto('/')
  await page.locator('#side').getByRole('button', { name: 'New chat', exact: true }).click()
  const view = chat(page, 't_new1')
  await expect(view).toBeVisible()

  await toggle(page, 't_new1')
  const drawer = view.locator('.chat-pane-term')
  await expect(drawer).toBeVisible()
  // Asked for by thread: the hub resolves machine, account and folder.
  expect(hub.sessionCalls.filter(([m]) => m === 'POST').map(([, b]) => b.thread)).toEqual(['t_new1'])
  await expect(drawer.locator('.chat-term-title')).toHaveText('Terminal · dev@hub · /home/dev')
  await expect(drawer.locator('.term-host')).toBeVisible()
  const box = await drawer.boundingBox()
  const host = await view.boundingBox()
  expect(Math.round(box.height)).toBe(280)
  expect(Math.round(box.y + box.height)).toBe(Math.round(host.y + host.height)) // at the bottom
  // The chat is still there above it, and not under the sidebar.
  await expect(view.locator('.chat-input')).toBeVisible()
  expect(box.x).toBeGreaterThanOrEqual(256)

  // Resize by the top edge: 100 px taller, remembered for this chat.
  const edge = drawer.locator('.chat-term-edge')
  const e = await edge.boundingBox()
  await page.mouse.move(e.x + e.width / 2, e.y + e.height / 2)
  await page.mouse.down()
  await page.mouse.move(e.x + e.width / 2, e.y + e.height / 2 - 100, { steps: 5 })
  await page.mouse.up()
  await expect.poll(async () => Math.round((await drawer.boundingBox()).height)).toBeGreaterThanOrEqual(378)
  const resized = Math.round((await drawer.boundingBox()).height)
  expect(resized).toBeLessThanOrEqual(382)

  // A chat's terminal is not a terminal row of its own on the Terminals page.
  await deskPlace(page, 'Terminals')
  await expect(page.locator('.app-page[data-page="terminals"] .nav-slim[data-state]')).toHaveCount(0)
  await deskPlace(page, 'Home') // the page the reload below lands on

  // After a reload the chat and its terminal come back, at that height,
  // behind Home (the page opens on Home): its row brings it to the front.
  await page.reload()
  await expect(page.locator('.home-host')).toBeVisible()
  await page.locator('#side .nav-card').first().click()
  await expect(page.locator('.home-host')).toBeHidden()
  await expect(chat(page, 't_new1').locator('.chat-pane-term')).toBeVisible()
  await expect.poll(async () => Math.round((await chat(page, 't_new1').locator('.chat-pane-term').boundingBox()).height)).toBe(resized)
  expect(hub.sessionCalls.filter(([m]) => m === 'POST')).toHaveLength(1)

  // The toggle hides it (its session goes on) and shows it again.
  await toggle(page, 't_new1')
  await expect(chat(page, 't_new1').locator('.chat-pane-term')).toBeHidden()
  expect(hub.sessionCalls.filter(([m]) => m === 'DELETE')).toEqual([])
  await toggle(page, 't_new1')
  await expect(chat(page, 't_new1').locator('.chat-pane-term')).toBeVisible()

  // Close ends the session; the chat gets the whole space.
  await chat(page, 't_new1').getByRole('button', { name: 'Close the terminal' }).click()
  await expect(chat(page, 't_new1').locator('.chat-pane-term')).toBeHidden()
  await expect.poll(() => hub.sessionCalls.filter(([m]) => m === 'DELETE').length).toBe(1)
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true })

  test('the terminal is a full-screen page over the chat, with a way back', async ({ page }) => {
    await liveHub(page)
    await page.goto('/')
    await page.locator('#side').getByRole('button', { name: 'New chat', exact: true }).tap()
    const view = chat(page, 't_new1')
    await expect(view).toBeVisible()
    await toggle(page, 't_new1')
    const pane = view.locator('.chat-pane-term')
    await expect(pane).toBeVisible()
    // Over the whole chat: the same box as the chat itself.
    const box = await pane.boundingBox()
    const whole = await view.boundingBox()
    expect(Math.round(box.width)).toBe(Math.round(whole.width))
    expect(Math.round(box.height)).toBe(Math.round(whole.height))
    expect(Math.round(box.height)).toBeGreaterThan(700)
    await expect(view.locator('.chat-term-edge')).toBeHidden()
    // The keypad types into it while it is in front.
    await expect(page.locator('#keypad')).toHaveAttribute('data-chat', 'false')
    await view.getByRole('button', { name: '‹ Chat' }).tap()
    await expect(pane).toBeHidden()
    await expect(view.locator('.chat-input')).toBeVisible()
    await expect(page.locator('#keypad')).toHaveAttribute('data-chat', 'true')
    // The header's button goes back to it.
    await toggle(page, 't_new1')
    await expect(pane).toBeVisible()
  })
})

test('a machine that cannot run a chat offers a plain terminal there to set it up', async ({ page }) => {
  const hosts = [
    { name: 'hub', fqdn: '', user: 'dev', online: true, known: true },
    { name: 'box', fqdn: '', user: 'dev', online: true, known: true },
    { name: 'devbox-1', fqdn: '', user: '', online: true, known: true },
  ]
  const hub = await liveHub(page, { hosts })
  await page.goto('/')
  await page.locator('#side').getByRole('button', { name: 'New chat', exact: true }).click()
  const sheet = page.locator('[data-modal="new-chat"]')
  await expect(sheet).toBeVisible()
  const row = sheet.locator('.chat-new-row', { hasText: 'devbox-1' })
  await expect(row.locator('.chat-new-machine')).toBeDisabled()
  await row.getByRole('button', { name: 'Open terminal to set up' }).click()
  await expect(sheet).toHaveCount(0)
  await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
  expect(hub.sessionCalls.filter(([m, b]) => m === 'POST' && b.host === 'devbox-1')).toHaveLength(1)
  await deskPlace(page, 'Terminals')
  await expect(page.locator('.app-page[data-page="terminals"] .nav-slim[data-state]')).toHaveCount(1)
})
