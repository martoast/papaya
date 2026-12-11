import { test, expect } from '@playwright/test'

// Not sent, against 13-not-sent.json: a queued message and an approval answer
// that never left the hub because the session that sent them ended first.
// Both say so, and both texts can be put back in the composer.

const MSG_NOT_SENT = 'this message was not sent because the session that sent it ended; send it again'
const ANS_WITHDRAWN = 'the approval was withdrawn before it was sent'

const mock = (page, fn) => page.evaluate(fn)
const waitingFor = (page) => mock(page, () => window.papayaChatMock?.waitingFor?.type ?? null)
const input = (page) => page.locator('.chat-input')
const card = (page, id) => page.locator(`.chat-row[data-item-id="${id}"] .chat-card`)
const userRow = (page, text) => page.locator('.chat-row[data-type="user_message"]', { hasText: text })
const notice = (page, text) => page.locator('.chat-row[data-type="notice"]', { hasText: text })

test('a cancelled queued message and an undelivered answer say "not sent" and give their words back', async ({ page }) => {
  await page.goto('/?chat-fixture=13-not-sent&chat-realtime=0')

  await expect.poll(() => waitingFor(page)).toBe('message.send')
  await input(page).fill('Check the build.')
  await input(page).press('Enter')
  await expect.poll(() => waitingFor(page)).toBe('message.send')
  await input(page).fill('Then deploy it to staging.')
  await input(page).press('Enter')
  // Queued: above the composer, not in the timeline.
  await expect(page.locator('.chat-queue-item')).toContainText('Then deploy it to staging.')
  await expect(userRow(page, 'Then deploy it to staging.')).toHaveCount(0)

  await expect.poll(() => waitingFor(page)).toBe('request.respond')
  await input(page).fill('Use the staging script instead.')
  await input(page).press('Enter')
  await expect.poll(() => mock(page, () => window.papayaChatMock?.finished)).toBe(true)

  // The answer: what was said, that it was not sent, and the hub's notice.
  const answer = card(page, 'claude:approval:a1')
  await expect(answer).toContainText('Your answer “Denied” · “Use the staging script instead.” was not sent.')
  await expect(answer).not.toContainText('Denied · “Use')
  await expect(notice(page, ANS_WITHDRAWN)).toBeVisible()

  // The message: off the queue strip, back in the timeline as not sent, with the hub's notice.
  await expect(page.locator('.chat-queue-item')).toHaveCount(0)
  const msg = userRow(page, 'Then deploy it to staging.')
  await expect(msg).toBeVisible()
  await expect(msg).toContainText('Not sent.')
  await expect(msg).not.toContainText('Queued')
  await expect(notice(page, MSG_NOT_SENT)).toBeVisible()
  // The first run's answer stays; nothing else started.
  await expect(page.locator('.chat-md', { hasText: 'The build passes.' })).toBeVisible()

  // Both texts come back into the composer, in front of what is typed, and nothing is sent.
  await input(page).fill('draft')
  await msg.getByRole('button', { name: 'Edit and send again' }).click()
  await expect(input(page)).toHaveValue('Then deploy it to staging.\n\ndraft')
  await expect(input(page)).toBeFocused()
  await answer.getByRole('button', { name: 'Put the words back in the composer' }).click()
  await expect(input(page)).toHaveValue('Use the staging script instead.\n\nThen deploy it to staging.\n\ndraft')

  expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])
  expect(await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'message.send' || c.type === 'request.respond').length)).toBe(3)
})
