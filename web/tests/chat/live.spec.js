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

test('chat on: + → Chat with an agent → the form checks, says a refusal, starts the thread; its tab runs a message', async ({ page }) => {
  const hub = await liveHub(page, { createAnswers: [{ status: 503, body: { error: NOT_INSTALLED } }] })
  await page.goto('/')
  await page.locator('#new-tab').click()
  await expect(page.locator('[data-modal="new-kind"]')).toBeVisible()
  await page.getByRole('button', { name: 'Chat with an agent' }).click()

  const form = page.locator('.chat-new-sheet')
  await expect(form.getByRole('heading', { name: 'Chat with an agent' })).toBeVisible()
  // Machines from the shell: the online one chosen, the offline one shown but disabled.
  await expect(form.locator('select[name="machine"]')).toHaveValue('hub')
  await expect(form.locator('option[value="laptop"]')).toHaveAttribute('disabled', '')
  await expect(form.locator('option[value="laptop"]')).toContainText('offline')
  // Defaults: the model 'default', agents start autonomous, no Plan without planMode.
  await expect(form.locator('select[name="model"]')).toHaveValue('default')
  await expect(form.locator('select[name="permMode"]')).toHaveValue('auto')
  await expect(form.locator('select[name="permMode"] option[value="plan"]')).toHaveCount(0)

  // The folder is required, and absolute.
  await form.getByRole('button', { name: 'Start' }).click()
  await expect(form).toContainText('Enter the folder the agent works in.')
  await expect(form.locator('input[name="cwd"]')).toBeFocused()
  await form.locator('input[name="cwd"]').fill('projects/demo')
  await form.getByRole('button', { name: 'Start' }).click()
  await expect(form).toContainText('Use a full path, starting with /.')
  expect(hub.creates).toEqual([])

  // A refusal of the hub, in words, on the form.
  await form.locator('input[name="cwd"]').fill('/tmp/papaya-chat-try')
  await form.locator('input[name="name"]').fill('Echo')
  await form.getByRole('button', { name: 'Start' }).click()
  await expect(form.getByRole('alert')).toHaveText('The agent cannot start there yet. Chat cannot run on hub: papaya-runner is not installed.')
  expect(hub.creates).toEqual([{ machine: 'hub', sshUser: '', cwd: '/tmp/papaya-chat-try', agent: 'claude', name: 'Echo', model: 'default', permMode: 'auto' }])

  // Created: the sheet goes, the thread's tab opens with the composer focused.
  await form.getByRole('button', { name: 'Start' }).click()
  await expect(form).toHaveCount(0)
  const tab = page.locator('.chat-host[data-chat-tab-id="chat:t_new2"]')
  await expect(tab).toBeVisible()
  await expect(tab.locator('.chat-input')).toBeFocused()
  await expect(page.locator('#tabs')).toContainText('Echo')

  // A message runs: streamed text, then the finished run.
  await tab.locator('.chat-input').fill('say hello')
  await tab.locator('.chat-input').press('Enter')
  await expect(tab.locator('.chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()
  await expect(tab.getByRole('button', { name: 'Send' })).toBeVisible()
  expect(hub.commands.filter((c) => c.type === 'message.send').map((c) => [c.threadId, c.text])).toEqual([['t_new2', 'say hello']])

  // The folder is remembered for that machine.
  await page.locator('#new-tab').click()
  await page.getByRole('button', { name: 'Chat with an agent' }).click()
  await expect(page.locator('.chat-new-sheet input[name="cwd"]')).toHaveValue('/tmp/papaya-chat-try')
  await page.keyboard.press('Escape')
  await expect(page.locator('.chat-new-sheet')).toHaveCount(0)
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
