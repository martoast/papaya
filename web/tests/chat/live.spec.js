import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

// The production entry (src/chat/live.js) and the page's frame with chat on
// (frame.js, PageSidebar.jsx; docs/chat/17-layout.md), against the stand-in
// chat routes (live-hub.js): chat off loads nothing of chat; chat on has no
// tab strip, the sidebar is the only navigation, New chat is pick the machine
// and go, and one chat is shown at a time.

const TWO = [
  { name: 'phone', fqdn: '', user: '', online: true, known: true },
  { name: 'hub', fqdn: '', user: 'dev', online: true, known: true },
  { name: 'box', fqdn: '', user: 'dev', online: true, known: true },
  { name: 'laptop', fqdn: '', user: 'dev', online: false, known: true },
]
const BODY = { sshUser: '', cwd: '', agent: 'claude', name: '', model: 'default', permMode: 'auto' }
const side = (page) => page.locator('#side')
const newChat = (page) => side(page).getByRole('button', { name: 'New chat', exact: true })
const row = (page, text) => side(page).locator('.nav-card', { hasText: text })
const chat = (page, id) => page.locator(`.chat-host[data-chat-tab-id="chat:${id}"]`)

// Clean terminal state on the dev server: terminal sessions outlive the page.
async function noSessions(page) {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
  })
}

test.beforeEach(async ({ page }) => noSessions(page))

test('chat off: the tab strip and + work as before, and no chat code or chat socket is loaded', async ({ page }) => {
  const urls = []
  page.on('request', (r) => urls.push(new URL(r.url()).pathname))
  await page.goto('/')
  await expect(page.locator('#tabbar')).toBeVisible()
  await expect(page.locator('#side')).toHaveCount(0)
  await page.locator('#new-tab').click()
  await expect(page.locator('[data-modal="new-session"]')).toBeVisible()
  await page.keyboard.press('Escape')
  expect(urls.filter((u) => /\/ws\/chat|\/api\/threads|\/assets\/(live|ApprovalGate|core)-/.test(u))).toEqual([])
})

test('chat on: no tab strip; the sidebar navigates; New chat with one machine starts at once; its chat runs a message', async ({ page }) => {
  const hub = await liveHub(page)
  await page.goto('/')
  await expect(page.locator('#tabbar')).toBeHidden()
  await expect(side(page)).toBeVisible()
  // The sidebar: 256 px, a 52 px header, search, New chat.
  expect(Math.round((await page.locator('aside.side').boundingBox()).width)).toBe(256)
  expect(Math.round((await side(page).locator('.nav-head').boundingBox()).height)).toBe(52)
  await expect(side(page).getByRole('searchbox', { name: 'Search chats' })).toBeVisible()

  await newChat(page).click()
  const view = chat(page, 't_new1')
  await expect(view).toBeVisible()
  expect(hub.creates).toEqual([{ machine: 'hub', ...BODY }])
  await expect(view.locator('.chat-input')).toBeFocused()
  // Its row: project "~" (home), "New chat · time", the machine's name on line 3, selected.
  const r = row(page, 'New chat')
  await expect(r).toHaveAttribute('aria-current', 'page')
  await expect(r.locator('.nav-project')).toHaveText('~')
  await expect(r.locator('.nav-machine')).toHaveText('hub')
  await expect(side(page)).not.toContainText('node:')

  await view.locator('.chat-input').fill('say hello')
  await view.locator('.chat-input').press('Enter')
  await expect(view.locator('.chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()
  await expect(view.getByRole('button', { name: 'Send' })).toBeVisible()
  expect(hub.commands.filter((c) => c.type === 'message.send').map((c) => [c.threadId, c.text])).toEqual([['t_new1', 'say hello']])
})

test('several machines: a list, the last one used first, the rest last with why; one click starts; a refusal is one line under it', async ({ page }) => {
  const hub = await liveHub(page, { hosts: TWO, createAnswers: [{ status: 503, body: { error: 'chat cannot run on box: papaya-runner is not installed' } }] })
  await page.goto('/')
  const openList = async () => {
    await newChat(page).click()
    const sheet = page.locator('[data-modal="new-chat"]')
    await expect(sheet.getByRole('heading', { name: 'Chat on which machine?' })).toBeVisible()
    return sheet
  }
  let sheet = await openList()
  const rows = sheet.locator('.chat-new-machine')
  await expect(rows).toHaveText([/^hub/, /^box/, /^phone\s*no account set up/, /^laptop\s*offline/])
  await expect(rows.nth(2)).toBeDisabled()
  await expect(rows.nth(3)).toBeDisabled()
  await expect(sheet.locator('input, select, textarea')).toHaveCount(0)
  await expect(rows.first()).toBeFocused()

  await sheet.getByRole('button', { name: /^box/ }).click()
  await expect(sheet.getByRole('alert')).toHaveText('The agent cannot start there yet. Chat cannot run on box: papaya-runner is not installed.')
  await sheet.getByRole('button', { name: /^box/ }).click()
  await expect(sheet).toHaveCount(0)
  expect(hub.creates).toEqual([{ machine: 'box', ...BODY }, { machine: 'box', ...BODY }])
  await expect(chat(page, 't_new2')).toBeVisible()
  await expect(row(page, 'New chat').locator('.nav-machine')).toHaveText('box')

  sheet = await openList()
  await expect(sheet.locator('.chat-new-machine')).toHaveText([/^box/, /^hub/, /^phone/, /^laptop/])
  await page.keyboard.press('Escape')
  await expect(sheet).toHaveCount(0)
})

test('existing chats: three-line rows in the sidebar, names never keys; one chat at a time; a reload shows the chat that was shown', async ({ page }) => {
  const hub = await liveHub(page, {
    threads: [
      { ...threadOf({ id: 't_first', name: 'First real run', machine: 'node:abc', cwd: '/home/dev/projects/notes' }), machineName: 'hub' },
      threadOf({ id: 't_second', name: 'Second', machine: 'node:def' }),
    ],
  })
  hub.threads[0].updatedAt += 10
  await page.goto('/')
  const first = row(page, 'First real run')
  await expect(first.locator('.nav-project')).toHaveText('NOnotes')
  await expect(first.locator('.nav-machine')).toHaveText('hub')
  // A machine the page cannot name shows nothing, never the key.
  await expect(row(page, 'Second').locator('.nav-machine')).toHaveText('')
  await expect(side(page)).not.toContainText('node:')
  // Newest first.
  await expect(side(page).locator('.nav-card .nav-title')).toHaveText(['First real run', 'Second'])

  await first.click()
  await expect(chat(page, 't_first')).toBeVisible()
  await expect(first).toHaveAttribute('aria-current', 'page')
  await row(page, 'Second').click()
  await expect(chat(page, 't_second')).toBeVisible()
  // One chat shown at a time: the other's page is kept hidden (a quick way back), not shown.
  const shown = () => page.evaluate(() => [...document.querySelectorAll('.chat-host')].filter((h) => h.dataset.active === 'true' && getComputedStyle(h).visibility !== 'hidden').length)
  expect(await shown()).toBe(1)
  await expect(chat(page, 't_first')).toBeHidden()
  await row(page, 'First real run').click()
  expect(await shown()).toBe(1)
  await expect(chat(page, 't_second')).toBeHidden()

  await chat(page, 't_first').locator('.chat-input').fill('say hello')
  await chat(page, 't_first').locator('.chat-input').press('Enter')
  await expect(chat(page, 't_first').locator('.chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()
  await page.reload()
  await expect(chat(page, 't_first')).toBeVisible()
  await expect(chat(page, 't_first').locator('.chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()
  await expect(row(page, 'First real run')).toHaveAttribute('aria-current', 'page')
})

test('terminals: the existing terminal sessions are a shelf in the sidebar; a row opens one, its menu closes it', async ({ page }) => {
  await liveHub(page)
  await page.goto('/healthz')
  await page.evaluate(() => fetch('/api/sessions', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ host: 'devbox-1', name: 'build-watch', cols: 80, rows: 24 }) }))
  await page.goto('/')
  const shelf = side(page).locator('[data-shelf="terminals"]')
  await expect(shelf.locator('.nav-shelf-head')).toContainText('Terminals')
  const t = shelf.locator('.nav-slim', { hasText: 'build-watch' })
  await t.click()
  await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
  await expect(t).toHaveAttribute('aria-current', 'page')
  await t.click({ button: 'right' })
  await page.getByRole('menu').getByRole('menuitem', { name: 'Close' }).click()
  await expect(shelf.locator('.nav-slim[data-state]')).toHaveCount(0)
  // The shelf stays, with New terminal.
  await expect(shelf.getByRole('button', { name: 'New terminal' })).toBeVisible()
})

test("the top bar's controls are reachable from the sidebar foot; the sidebar collapses with Ctrl+B and comes back", async ({ page }) => {
  await liveHub(page)
  await page.goto('/')
  const foot = side(page).locator('.nav-foot')
  await expect(foot.getByRole('button', { name: 'Machines' })).toBeVisible()
  await expect(foot.getByRole('button', { name: 'Themes' })).toBeVisible()
  await expect(foot.getByRole('button', { name: 'Devices' })).toBeVisible()
  await foot.getByRole('button', { name: 'Themes' }).click()
  await expect(page.locator('[data-modal], [role="dialog"]').first()).toBeVisible()
  await page.keyboard.press('Escape')

  await page.locator('body').click({ position: { x: 600, y: 400 } })
  await page.keyboard.press('Control+b')
  await expect(page.locator('aside.side')).toBeHidden()
  await page.getByRole('button', { name: 'Show the sidebar' }).first().click()
  await expect(page.locator('aside.side')).toBeVisible()
  // The width is the default again after a double click on the rail.
  await page.locator('.side-rail').dblclick()
  expect(Math.round((await page.locator('aside.side').boundingBox()).width)).toBe(256)
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true })

  test('the chat list is the home screen; a tap on New chat and a machine lands in the chat full screen; back returns to the list', async ({ page }) => {
    const hub = await liveHub(page, { hosts: TWO })
    await page.goto('/')
    await expect(page.locator('#tabbar')).toBeHidden()
    const box = await page.locator('aside.side').boundingBox()
    expect(Math.round(box.width)).toBe(390)
    await newChat(page).tap()
    const sheet = page.locator('[data-modal="new-chat"] .chat-new-sheet')
    await expect(sheet.locator('.chat-new-grabber')).toBeVisible()
    for (const r of await sheet.locator('.chat-new-machine').all()) expect((await r.boundingBox()).height).toBeGreaterThanOrEqual(44)
    await sheet.getByRole('button', { name: /^hub/ }).tap()
    const view = chat(page, 't_new1')
    await expect(view).toBeVisible()
    expect(hub.creates).toEqual([{ machine: 'hub', ...BODY }])
    await expect(view.locator('.chat-input')).toBeFocused()
    await expect(page.locator('aside.side')).toBeHidden()
    await view.getByRole('button', { name: 'Back to chats' }).tap()
    await expect(page.locator('aside.side')).toBeVisible()
    for (const r of await page.locator('.ph-pane[data-pane="chats"] .ph-row').all()) expect((await r.boundingBox()).height).toBeGreaterThanOrEqual(44)
  })
})

test('in the chat: rename from the title (the sidebar follows), the folder in the header, Full access asks for Confirm it is you in place', async ({ page }) => {
  const hub = await liveHub(page, { hello: { ...HELLO, approveHere: false, approval: 'confirm' } })
  await page.goto('/')
  await newChat(page).click()
  const view = chat(page, 't_new1')
  await expect(view).toBeVisible()
  await expect(view.locator('.chat-folder')).toHaveText('/home/dev')
  await expect(view.locator('.chat-machine')).toHaveCount(0)

  await view.getByRole('button', { name: /^Rename / }).click()
  await view.getByRole('textbox', { name: 'Chat name' }).fill('Deploy check')
  await view.getByRole('textbox', { name: 'Chat name' }).press('Enter')
  await expect(view.locator('.chat-title')).toHaveText('Deploy check')
  await expect(row(page, 'Deploy check')).toBeVisible()
  expect(hub.commands.filter((c) => c.type === 'thread.set').map(({ clientId, ...c }) => c)).toEqual([{ type: 'thread.set', threadId: 't_new1', name: 'Deploy check' }])

  const mode = view.locator('.chat-pick-mode')
  await expect(mode.locator('option[value="full"]')).toHaveText('Full access · needs Confirm it is you')
  await mode.selectOption('full')
  await expect(view.locator('.chat-full-need')).toContainText('Full access needs this device to approve.')
  await expect(mode).toHaveValue('auto')
  expect(hub.commands.filter((c) => c.type === 'thread.set' && c.permMode)).toEqual([])
  await view.locator('.chat-full-need').getByRole('button', { name: 'Confirm it is you' }).click()
  await expect(mode).toHaveValue('full')
  expect(hub.sessions).toBe(1)
  expect(hub.commands.filter((c) => c.type === 'thread.set' && c.permMode).map((c) => c.permMode)).toEqual(['full'])
})

test('Confirm it is you with chat on: the page socket reconnects and its hello turns approving on here', async ({ page }) => {
  const hub = await liveHub(page, { hello: { ...HELLO, approveHere: false, approval: 'confirm' } })
  await page.goto('/')
  await expect.poll(() => hub.helloCount).toBe(1)
  await side(page).locator('.nav-foot').getByRole('button', { name: 'Devices' }).click()
  const panel = page.locator('[data-modal="devices"]')
  await expect(panel).toBeVisible()
  await panel.getByRole('button', { name: 'Confirm it is you' }).click()
  await expect(panel).toContainText('Confirmed: approving from this device is on.')
  await expect(panel).not.toContainText('Confirmation requested')
  expect(hub.sessions).toBe(1)
  expect(hub.helloCount).toBe(2)
})
