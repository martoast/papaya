import { test, expect } from '@playwright/test'

// The hub's hello (wire.go HelloFrame): every capability is false until it
// arrives; controls follow it; a new hello replaces it; a new session needs a
// new connection.

const open = async (page, name, extra = '') => {
  await page.goto(`/?chat-fixture=${name}&chat-realtime=0${extra}`)
  await page.waitForFunction(() => Boolean(window.papayaChatMock))
}
const mock = (page, fn, arg) => page.evaluate(fn, arg)
const banner = (page) => page.locator('.chat-banner-request')
const PILOT = { commandStatus: true, planMode: false, steer: false, queueEdit: false, attachments: false, approveHere: true, models: ['opus', 'sonnet', 'haiku'] }
const ELSEWHERE = 'Approve from your phone or another enrolled device'

test('no hello: everything off; the picker offers only the current model', async ({ page }) => {
  await open(page, '01-plain-answer', '&chat-caps=none')
  await expect.poll(() => mock(page, () => window.papayaChatMock?.finished)).toBe(true)
  await page.locator('.chat-pick-model').click()
  expect(await page.locator('.chat-mp-popover .chat-mp-row-label').allTextContents()).toEqual(['Opus 5.5'])
  expect(await page.locator('.chat-pick-mode option').allTextContents()).not.toContain('Plan')
})

test('the pilot hello: models listed, no plan mode', async ({ page }) => {
  await open(page, '01-plain-answer')
  await page.locator('.chat-pick-model').click()
  // The thread's full model id (claude-opus-5-5) is the catalog's Opus, not a
  // row of its own (2c44d72).
  await expect.poll(() => page.locator('.chat-mp-popover .chat-mp-row-label').allTextContents()).toEqual(['Opus', 'Sonnet', 'Haiku'])
  expect(await page.locator('.chat-pick-mode option').allTextContents()).toEqual(['Supervised', 'Accept edits', 'Auto', 'Full access'])
})

test('without approveHere: approval buttons disabled with the words; typing is an ordinary message; keys do nothing', async ({ page }) => {
  await open(page, '10-requests', '&chat-caps=commandStatus')
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.requestId ?? null)).toBe('a_1')
  await expect(banner(page).getByRole('button', { name: 'Allow' })).toBeDisabled()
  await expect(banner(page).getByRole('button', { name: 'Deny' })).toBeDisabled()
  await expect(banner(page)).toContainText(ELSEWHERE)
  await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-card')).toContainText(ELSEWHERE)
  await expect(page.locator('.chat-input')).toHaveAttribute('placeholder', 'Ask anything')
  await page.locator('.chat-input').focus()
  await page.keyboard.press('Enter')
  await page.keyboard.press('Escape')
  expect(await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'request.respond').length)).toBe(0)
  await expect(page.locator('.chat-composer-actions .chat-btn-primary')).toHaveCount(0) // empty text, agent waiting: Stop only
})

test('a new hello on the same connection enables approving at once', async ({ page }) => {
  await open(page, '10-requests', '&chat-caps=commandStatus')
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.requestId ?? null)).toBe('a_1')
  await expect(banner(page).getByRole('button', { name: 'Allow' })).toBeDisabled()
  await mock(page, (caps) => window.papayaChatMock.setHello(caps), PILOT)
  await expect(banner(page).getByRole('button', { name: 'Allow' })).toBeEnabled()
  await expect(banner(page)).not.toContainText(ELSEWHERE)
})

test('after "confirm it is you": the socket is closed and reopened, and the new hello is read', async ({ page }) => {
  await open(page, '10-requests', '&chat-caps=commandStatus')
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.requestId ?? null)).toBe('a_1')
  // The hub will grant approving on the next connection only.
  await mock(page, (caps) => window.papayaChatMock.setHello(caps, { now: false }), PILOT)
  await expect(banner(page).getByRole('button', { name: 'Allow' })).toBeDisabled()
  const subs = () => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'thread.subscribe').length)
  const before = await subs()
  await page.evaluate(() => window.papayaChatDev.refreshSession())
  await expect.poll(subs).toBe(before + 1)
  await expect(banner(page).getByRole('button', { name: 'Allow' })).toBeEnabled()
})

test('a chat in Auto shows no permission picker; a chat in another mode shows it, so it can be put back', async ({ page }) => {
  await open(page, '14-undisclosed-thinking')
  await expect(page.locator('.chat-pick-model')).toBeVisible()
  await expect(page.locator('.chat-pick-mode')).toHaveCount(0)
  await open(page, '01-plain-answer')
  await expect(page.locator('.chat-pick-mode')).toHaveValue('supervised')
})
