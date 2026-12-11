import { test, expect } from '@playwright/test'

// The chat view against recorded fixtures, through the development entry
// ?chat-fixture=<name> (src/chat/devFixture.js). chat-realtime=0 plays each
// fixture as fast as possible instead of at its recorded pace. No backend is
// involved beyond serving the page.

const open = (page, name) => page.goto(`/?chat-fixture=${name}&chat-realtime=0`)

test('01-plain-answer: the header and the final assistant text are rendered', async ({ page }) => {
  await open(page, '01-plain-answer')
  const chat = page.locator('.chat')

  await expect(chat.locator('.chat-title')).toHaveText('Robin')
  await expect(chat.locator('.chat-machine')).toHaveText('hub')
  await expect(chat.locator('.chat-status-text')).toHaveText('Idle')

  const answer = chat.locator('.chat-row[data-type="assistant_message"] .chat-md')
  await expect(answer).toHaveCount(1)
  await expect(answer).toContainText('To force a deploy, delete the state file.')
  await expect(chat.locator('.chat-row[data-type="assistant_message"]')).toHaveAttribute('data-status', 'completed')
  await expect(chat.locator('.chat-row[data-type="user_message"] .chat-bubble-body')).toHaveText(
    'How does the deploy script decide whether to rebuild?',
  )
  // The tab bar shows the chat tab next to (here: instead of) terminal tabs.
  await expect(page.locator('[data-tab-id="chat-fixture-01-plain-answer"]')).toBeVisible()
})

test('05-attachments-xss-agent-message: HTML from the agent is text, never markup', async ({ page }) => {
  const dialogs = []
  page.on('dialog', async (dialog) => {
    dialogs.push(dialog.message())
    await dialog.dismiss()
  })

  await open(page, '05-attachments-xss-agent-message')
  const chat = page.locator('.chat')
  // The last row of the fixture: playback has reached the end.
  await expect(chat).toContainText('Replied to Atlas with the path.')

  await expect(chat).toContainText('<script>alert(1)</script>')
  await expect(chat).toContainText('<img src=x onerror=alert(2)>')
  expect(await page.evaluate(() => document.querySelectorAll('.chat script, .chat img[onerror]').length)).toBe(0)
  // The only images are attachment thumbnails served by the hub: the message's
  // own, and the picture a tool returned (proof media keeps it as hub media)
  // (fetched from the hub into an object URL; with no hub here, "Image unavailable").
  expect(await page.evaluate(() => [...document.querySelectorAll('.chat img')].filter((i) => !(i.closest('.chat-attach-image') && i.src.startsWith('blob:'))).length)).toBe(0)
  await expect(chat.locator('.chat-attach-image')).toHaveCount(2)
  expect(await page.evaluate(() => document.querySelectorAll('.chat a[href^="javascript:"]').length)).toBe(0)
  // A message from another agent is one folded line naming the sender.
  await expect(chat.locator('.chat-row[data-sender="agent"] .chat-mail-who')).toHaveText('Atlas → Robin')
  expect(await page.evaluate(() => window.papayaChatMock.mismatches.length)).toBe(0)
  expect(dialogs).toEqual([])
})

test('02-tools-approval: the fixture waits for the allow command and then completes', async ({ page }) => {
  await open(page, '02-tools-approval')
  const chat = page.locator('.chat')
  await expect(chat.locator('.chat-status-text')).toHaveText('Needs approval')

  // The approval card has no buttons until U5; the command is sent through the mock.
  const ack = await page.evaluate(() =>
    window.papayaChatMock.send({ type: 'request.respond', requestId: 'q_1', decision: 'allow' }),
  )
  expect(ack.ok).toBe(true)

  await expect(chat.locator('.chat-status-text')).toHaveText('Idle')
  await expect(chat.locator('.chat-row[data-type="checkpoint"]')).toHaveCount(1)
  expect(await page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)
})

test('without the parameter nothing of the chat is loaded', async ({ page }) => {
  await page.goto('/')
  await expect(page.locator('#tabs')).toBeAttached()
  await expect(page.locator('.chat')).toHaveCount(0)
  const chatAssets = await page.evaluate(() =>
    performance.getEntriesByType('resource').filter((r) => /devFixture|plain-answer/.test(r.name)).length,
  )
  expect(chatAssets).toBe(0)
})
