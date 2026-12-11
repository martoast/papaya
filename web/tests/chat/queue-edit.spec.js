import { test, expect } from '@playwright/test'

// Queued messages can be reworded and removed, against 15-queue-edit.json.
// Every command must equal the fixture's _expect (the mock refuses anything
// else and records it in mismatches).

const mock = (page, fn) => page.evaluate(fn)
const waitingFor = (page) => mock(page, () => window.papayaChatMock?.waitingFor ?? null)
const input = (page) => page.locator('.chat-input')
const queue = (page) => page.locator('.chat-queue-item')
const field = (page) => page.locator('.chat-queue-field')
const edit = (item) => item.getByRole('button', { name: 'Edit waiting message' })
const remove = (item) => item.getByRole('button', { name: 'Remove waiting message' })
const noMismatches = async (page) => expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])

async function queueOne(page) {
  await page.goto('/?chat-fixture=15-queue-edit&chat-realtime=0')
  await expect.poll(async () => (await waitingFor(page))?.type).toBe('message.send')
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect.poll(async () => (await waitingFor(page))?.text).toBe('Then fix what it finds.')
  await input(page).fill('Then fix what it finds.')
  await input(page).press('Enter')
  await expect(queue(page)).toContainText('Then fix what it finds.')
  await expect.poll(async () => (await waitingFor(page))?.type).toBe('queue.edit')
}

test('a queued message is reworded in place, then removed', async ({ page }) => {
  await queueOne(page)

  // Edit opens the message's own words, with the caret in them.
  await edit(queue(page)).click()
  await expect(field(page)).toBeFocused()
  await expect(field(page)).toHaveValue('Then fix what it finds.')
  // Escape puts it away unchanged and sends nothing.
  await field(page).fill('Something else entirely')
  await field(page).press('Escape')
  await expect(field(page)).toHaveCount(0)
  await expect(queue(page)).toContainText('Then fix what it finds.')

  // Save sends the new words; the message keeps its place in the queue. The
  // fixture answers the edit only once it is waiting for it: wait for that,
  // not read it once (flaky in CI: Save's answer never came).
  await expect.poll(async () => (await waitingFor(page))?.type).toBe('queue.edit')
  await edit(queue(page)).click()
  await expect(field(page)).toBeFocused()
  await field(page).fill('Then fix only the first warning.')
  await page.getByRole('button', { name: 'Save' }).click()
  await expect(field(page)).toHaveCount(0)
  await expect(queue(page)).toHaveCount(1)
  await expect(queue(page)).toContainText('Then fix only the first warning.')

  // A second message waits behind it.
  await expect.poll(async () => (await waitingFor(page))?.type).toBe('message.send')
  await input(page).fill('And run the tests.')
  await input(page).press('Enter')
  await expect(queue(page)).toHaveCount(2)
  await expect(queue(page).nth(1)).toContainText('And run the tests.')

  // Remove takes the first off the queue without taking the caret from the composer.
  await expect.poll(async () => (await waitingFor(page))?.op).toBe('cancel')
  await input(page).focus()
  await remove(queue(page).first()).click()
  await expect(queue(page)).toHaveCount(1)
  await expect(queue(page)).toContainText('And run the tests.')
  await expect(input(page)).toBeFocused()
  await expect.poll(() => mock(page, () => window.papayaChatMock?.finished)).toBe(true)

  // The removed message is nowhere: not in the timeline, not as "Not sent".
  await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)
  await expect(page.locator('.chat-not-sent')).toHaveCount(0)
  await expect(page.locator('.chat-banner-error')).toHaveCount(0)
  await noMismatches(page)
})

test('Enter saves the new words on a desktop keyboard', async ({ page }) => {
  await queueOne(page)
  await edit(queue(page)).click()
  await expect(field(page)).toBeFocused()
  await field(page).fill('Then fix only the first warning.')
  await field(page).press('Enter')
  await expect(field(page)).toHaveCount(0)
  await expect(queue(page)).toContainText('Then fix only the first warning.')
  await noMismatches(page)
})

test('without the capability the queued message has no controls', async ({ page }) => {
  await page.goto('/?chat-fixture=15-queue-edit&chat-realtime=0&chat-caps=commandStatus,approveHere')
  await expect.poll(async () => (await waitingFor(page))?.type).toBe('message.send')
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect.poll(async () => (await waitingFor(page))?.text).toBe('Then fix what it finds.')
  await input(page).fill('Then fix what it finds.')
  await input(page).press('Enter')
  await expect(queue(page)).toContainText('Then fix what it finds.')
  await expect(queue(page).getByRole('button')).toHaveCount(0)
})
