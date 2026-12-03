import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

// The production entry (src/chat/live.js), against the stand-in chat routes
// (live-hub.js): chat off loads nothing of chat; chat on offers it under +,
// the form starts a thread or says why not, and the thread's tab opens and runs.

const NOT_INSTALLED = 'chat cannot run on hub: papaya-runner is not installed'

test('chat off: + opens the terminal dialog, and no chat code or chat socket is loaded', async ({ page }) => {
  const urls = []
  page.on('request', (r) => urls.push(new URL(r.url()).pathname))
  await page.goto('/')
  await page.locator('#new-tab').click()
  await expect(page.locator('[data-modal="new-session"]')).toBeVisible()
  await expect(page.locator('[data-modal="new-kind"]')).toHaveCount(0)
  await page.keyboard.press('Escape')
  expect(urls.filter((u) => /\/ws\/chat|\/api\/threads|\/assets\/(live|ApprovalGate|core)-/.test(u))).toEqual([])
})

const TWO = [
  { name: 'phone', fqdn: '', user: '', online: true, known: true },
  { name: 'hub', fqdn: '', user: 'dev', online: true, known: true },
  { name: 'box', fqdn: '', user: 'dev', online: true, known: true },
  { name: 'laptop', fqdn: '', user: 'dev', online: false, known: true },
]
const BODY = { sshUser: '', cwd: '', agent: 'claude', name: '', model: 'default', permMode: 'auto' }

test('one machine a chat can start on: + → Chat starts it at once (home folder, default model, Auto); its tab runs a message', async ({ page }) => {
  const hub = await liveHub(page)
  await page.goto('/')
  await page.locator('#new-tab').click()
  await expect(page.getByRole('button', { name: 'Chat with an agent' })).toBeFocused()
  await page.keyboard.press('Enter')
  const tab = page.locator('.chat-host[data-chat-tab-id="chat:t_new1"]')
  await expect(tab).toBeVisible()
  await expect(page.locator('[data-modal="new-chat"]')).toHaveCount(0)
  expect(hub.creates).toEqual([{ machine: 'hub', ...BODY }])
  await expect(tab.locator('.chat-input')).toBeFocused()
  // The status line names the machine chosen, not its identity key.
  await expect(page.locator('#status-left')).toContainText('dev@hub')

  await tab.locator('.chat-input').fill('say hello')
  await tab.locator('.chat-input').press('Enter')
  await expect(tab.locator('.chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()
  await expect(tab.getByRole('button', { name: 'Send' })).toBeVisible()
  expect(hub.commands.filter((c) => c.type === 'message.send').map((c) => [c.threadId, c.text])).toEqual([['t_new1', 'say hello']])
})

test('several machines: a list, the last one used first, the rest last with why; one click starts; a refusal is one line under it', async ({ page }) => {
  const hub = await liveHub(page, { hosts: TWO, createAnswers: [{ status: 503, body: { error: 'chat cannot run on box: papaya-runner is not installed' } }] })
  await page.goto('/')
  const openList = async () => {
    await page.locator('#new-tab').click()
    await page.getByRole('button', { name: 'Chat with an agent' }).click()
    const sheet = page.locator('[data-modal="new-chat"]')
    await expect(sheet.getByRole('heading', { name: 'Chat on which machine?' })).toBeVisible()
    return sheet
  }
  let sheet = await openList()
  const rows = sheet.locator('.chat-new-machine')
  await expect(rows).toHaveText([/^hub/, /^box/, /^phone\s*no account set up/, /^laptop\s*offline/])
  await expect(rows.nth(2)).toBeDisabled()
  await expect(rows.nth(3)).toBeDisabled()
  // Nothing to type, nothing else to choose.
  await expect(sheet.locator('input, select, textarea')).toHaveCount(0)
  await expect(sheet.locator('.chat-new-grabber')).toBeHidden()
  await expect(rows.first()).toBeFocused()

  await sheet.getByRole('button', { name: /^box/ }).click()
  await expect(sheet.getByRole('alert')).toHaveText('The agent cannot start there yet. Chat cannot run on box: papaya-runner is not installed.')
  await sheet.getByRole('button', { name: /^box/ }).click()
  await expect(sheet).toHaveCount(0)
  expect(hub.creates).toEqual([{ machine: 'box', ...BODY }, { machine: 'box', ...BODY }])
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_new2"]')).toBeVisible()

  // Next time the last machine used is first.
  sheet = await openList()
  await expect(sheet.locator('.chat-new-machine')).toHaveText([/^box/, /^hub/, /^phone/, /^laptop/])
  await page.keyboard.press('Escape')
  await expect(sheet).toHaveCount(0)
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true })

  test('a bottom sheet with a grabber, rows of 44 px; a tap on a machine lands in the chat with the composer focused', async ({ page }) => {
    const hub = await liveHub(page, { hosts: TWO })
    await page.goto('/')
    await page.locator('#new-tab').tap()
    await page.getByRole('button', { name: 'Chat with an agent' }).tap()
    const sheet = page.locator('[data-modal="new-chat"] .chat-new-sheet')
    await expect(sheet).toBeVisible()
    await expect(sheet.locator('.chat-new-grabber')).toBeVisible()
    const box = await sheet.boundingBox()
    expect(Math.round(box.width)).toBe(390)
    expect(Math.round(box.y + box.height)).toBe(844) // on the bottom edge
    for (const r of await sheet.locator('.chat-new-machine').all()) expect((await r.boundingBox()).height).toBeGreaterThanOrEqual(44)
    await sheet.getByRole('button', { name: /^hub/ }).tap()
    const tab = page.locator('.chat-host[data-chat-tab-id="chat:t_new1"]')
    await expect(tab).toBeVisible()
    expect(hub.creates).toEqual([{ machine: 'hub', ...BODY }])
    await expect(tab.locator('.chat-input')).toBeFocused()
  })
})

test('existing threads: listed under +, each opens (or focuses) its own tab, and open chat tabs come back after a reload', async ({ page }) => {
  const hub = await liveHub(page, {
    threads: [threadOf({ id: 't_first', name: 'First real run', machine: 'node:abc' }), threadOf({ id: 't_second', name: 'Second' })],
  })
  hub.threads[0].updatedAt += 10 // the newest first
  await page.goto('/')
  await page.locator('#new-tab').click()
  const list = page.locator('[data-modal="new-kind"] [data-chat-threads]')
  await expect(list.getByRole('button')).toHaveText(['First real run', 'Second'])
  await list.getByRole('button', { name: 'First real run' }).click()
  const first = page.locator('.chat-host[data-chat-tab-id="chat:t_first"]')
  await expect(first).toBeVisible()
  await expect(first.locator('.chat-input')).toBeFocused()

  // From the chat window's own list, another thread opens in its own tab.
  await first.locator('.chat-side-row', { hasText: 'Second' }).click()
  const second = page.locator('.chat-host[data-chat-tab-id="chat:t_second"]')
  await expect(second).toBeVisible()
  await expect(first).toBeHidden()
  // Chosen again under +, an open thread is brought forward, not opened twice.
  await page.locator('#new-tab').click()
  await list.getByRole('button', { name: 'First real run' }).click()
  await expect(first).toBeVisible()
  await expect(page.locator('.chat-host')).toHaveCount(2)

  // A message, then a reload: both tabs are back, on the same threads, with what was said.
  await first.locator('.chat-input').fill('say hello')
  await first.locator('.chat-input').press('Enter')
  await expect(first.locator('.chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()
  await page.waitForTimeout(1200) // the remembered list is written once a second
  await page.reload()
  await expect(page.locator('.chat-host')).toHaveCount(2)
  await expect(page.locator('#tabs')).toContainText('First real run')
  await expect(page.locator('#tabs')).toContainText('Second')
  await page.locator('#tabs [data-tab-id="chat:t_first"]').click()
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_first"] .chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()
  // A thread the hub no longer lists is not put back.
  hub.threads.splice(1, 1)
  await page.reload()
  await expect(page.locator('.chat-host')).toHaveCount(1)
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_first"]')).toHaveCount(1)
})

test('Confirm it is you with chat on: the page socket reconnects and its hello turns approving on here', async ({ page }) => {
  const hub = await liveHub(page, { hello: { ...HELLO, approveHere: false, approval: 'confirm' } })
  await page.goto('/')
  await expect.poll(() => hub.helloCount).toBe(1)
  await page.locator('#more').click()
  await page.locator('#devices-item').click()
  const panel = page.locator('[data-modal="devices"]')
  await expect(panel).toBeVisible()
  await panel.getByRole('button', { name: 'Confirm it is you' }).click()
  // The page's socket answered: no "checked when a chat is open".
  await expect(panel).toContainText('Confirmed: approving from this device is on.')
  await expect(panel).not.toContainText('Confirmation requested')
  expect(hub.sessions).toBe(1)
  expect(hub.helloCount).toBe(2)
})
