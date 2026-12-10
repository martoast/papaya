import { test, expect } from '@playwright/test'

// Sol's should-fix items after 655f69e: same-answer-only retries at the send
// boundary, and "Confirm it is you" retried after a temporary failure.

const open = (page, name, extra = '') => page.goto(`/?chat-fixture=${name}&chat-realtime=0${extra}`)
const mock = (page, fn, arg) => page.evaluate(fn, arg)
const input = (page) => page.locator('.chat-input')
const banner = (page) => page.locator('.chat-banner-request')
const responds = (page) => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'request.respond'))
const waitingId = (page) => mock(page, () => window.papayaChatMock?.waitingFor?.requestId ?? null)
const HERE = { commandStatus: true, planMode: false, steer: false, queueEdit: false, attachments: false, approveHere: true, approval: 'here', models: ['opus', 'sonnet', 'haiku'] }

test('a typed decline whose outcome is unknown: different words are not sent; the same words go with the same id', async ({ page }) => {
  await open(page, '10-requests')
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await mock(page, () => window.papayaChatMock.loseNextAck({ applied: false }))
  await input(page).fill('Use npm ci instead.')
  await input(page).press('Enter')
  await expect(banner(page).locator('.chat-req-error')).toContainText('You answered “Denied”.', { timeout: 15_000 })
  // Different feedback through the composer: refused at the boundary, words kept.
  await input(page).fill('Use pnpm instead.')
  await input(page).press('Enter')
  await expect(input(page)).toHaveValue(/Use pnpm instead\./)
  expect((await responds(page)).length).toBe(1)
  // The same words go again, with the same id, and the fixture goes on.
  await input(page).fill('Use npm ci instead.')
  await input(page).press('Enter')
  await expect.poll(() => waitingId(page)).toBe('a_3')
  const ids = (await responds(page)).map((c) => c.clientId)
  expect(ids.length).toBe(2)
  expect(ids[0]).toBe(ids[1])
  expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])
})

test('Confirm it is you after a temporary failure: Try again, approving off meanwhile, then it works', async ({ page }) => {
  let n = 0
  await page.route('**/api/chat/session', async (route) => {
    n++
    if (n === 1) await route.abort('connectionfailed')
    else if (n === 2) await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'Papaya is restarting.' }) })
    else await route.fulfill({ status: 204 })
  })
  await open(page, '10-requests', '&chat-caps=commandStatus,approval=confirm')
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await mock(page, (caps) => window.papayaChatMock.setHello(caps, { now: false }), HERE)
  const action = page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-confirm')
  await action.click()
  await expect(action).toHaveText('Try again')
  await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-gate')).toContainText('could not be reached')
  await expect(banner(page).getByRole('button', { name: 'Deny' })).toBeDisabled()
  await action.click()
  await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-gate')).toContainText('Papaya is restarting. Try again.')
  await expect(banner(page).getByRole('button', { name: 'Deny' })).toBeDisabled()
  await action.click()
  await expect(page.locator('.chat-confirm')).toHaveCount(0)
  await expect(banner(page).getByRole('button', { name: 'Deny' })).toBeEnabled()
  expect(n).toBe(3)
})
