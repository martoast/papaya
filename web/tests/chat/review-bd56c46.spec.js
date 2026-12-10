import { test, expect } from '@playwright/test'

// The review of bd56c46 (docs/chat/reviews/chat-ui-bd56c46.md): status
// lookups are their own frame and a lookup error is never a refusal; a closed
// thread's question timer sends nothing; "Confirm it is you" from an
// eligible device; unknown request answers block conflicting decisions.

const open = (page, name, extra = '') => page.goto(`/?chat-fixture=${name}&chat-realtime=0${extra}`)
const mock = (page, fn, arg) => page.evaluate(fn, arg)
const input = (page) => page.locator('.chat-input')
const pending = (page) => page.locator('.chat-pending')
const banner = (page) => page.locator('.chat-banner-request')
const sends = (page) => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'message.send'))
const responds = (page) => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'request.respond'))
const waitingId = (page) => mock(page, () => window.papayaChatMock?.waitingFor?.requestId ?? null)
const HERE = { commandStatus: true, planMode: false, steer: false, queueEdit: false, attachments: false, approveHere: true, approval: 'here', models: ['opus', 'sonnet', 'haiku'] }

async function sendLost(page, opts) {
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.type ?? null)).toBe('message.send')
  await mock(page, (o) => window.papayaChatMock.loseNextAck(o), opts)
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect(pending(page)).toHaveCount(1)
}

test('a failed lookup is not a refusal; a successful late ack then settles the attempt', async ({ page }) => {
  await open(page, '08-composer')
  await mock(page, () => window.papayaChatMock.failLookups(1))
  await sendLost(page, { applied: true })
  await expect.poll(() => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'command.status').length), { timeout: 15_000 }).toBe(1)
  // The lookup answered "error": nothing known; still on screen, nothing restored, no "Not sent".
  await expect(pending(page)).toContainText('May not have been sent.')
  await expect(input(page)).toHaveValue('')
  await expect(page.locator('.chat-banner-error')).toHaveCount(0)
  await mock(page, () => window.papayaChatMock.releaseLostAcks())
  await expect(pending(page)).toHaveCount(0)
  await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)
  expect((await sends(page)).length).toBe(1)
})

test('a real ack after an earlier "none" wins: the attempt is settled, not left uncertain', async ({ page }) => {
  await open(page, '08-composer')
  await sendLost(page, { applied: true })
  await mock(page, () => window.papayaChatMock.expireReceipts())
  await expect(pending(page)).toContainText('Papaya has no record of it any more.', { timeout: 15_000 })
  const id = (await sends(page))[0].clientId
  await mock(page, (clientId) => window.papayaChatMock.hubSend({ type: 'ack', clientId, ok: true, itemId: 'u1' }), id)
  await expect(pending(page)).toHaveCount(0)
  await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)
})

test('a question answered with its final pick, then the thread closed before the pause ends: zero commands', async ({ page }) => {
  await open(page, '10-requests')
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await input(page).fill('Use npm ci instead.')
  await input(page).press('Enter')
  await expect.poll(() => waitingId(page)).toBe('a_3')
  await banner(page).getByRole('button', { name: 'Always allow this session' }).click()
  await expect.poll(() => waitingId(page)).toBe('q_4')
  await input(page).focus()
  await page.keyboard.press('2')
  await expect(banner(page)).toContainText('Question 2 of 2')
  const before = (await responds(page)).length
  // The final pick and the closure in the same moment: the 250 ms pause has not ended.
  await page.evaluate(() => {
    document.querySelector('.chat-banner-request .chat-option').click()
    window.papayaChatMock.hubSend({ type: 'thread.closed', threadId: 't_demo1', code: 'forbidden' })
  })
  await expect(page.locator('.chat-closed')).toBeVisible()
  await page.waitForTimeout(800)
  expect((await responds(page)).length).toBe(before)
})

test.describe('approving from this device', () => {
  test('no session → Confirm it is you → mint → reconnect → hello → one approval', async ({ page }) => {
    const mints = []
    await page.route('**/api/chat/session', async (route) => {
      mints.push([route.request().method(), route.request().postData()])
      await route.fulfill({ status: 204 })
    })
    await open(page, '10-requests', '&chat-caps=commandStatus,approval=confirm')
    await expect.poll(() => waitingId(page)).toBe('a_1')
    expect(await page.context().cookies()).toEqual([])
    // The action is on the card, with its reason, never bare in the header; approving is off until then.
    await expect(page.locator('.chat-header .chat-confirm')).toHaveCount(0)
    await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-confirm')).toHaveText('Confirm it is you')
    await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-confirm')).toBeVisible()
    await expect(banner(page).getByRole('button', { name: 'Deny' })).toBeDisabled()
    // The hub will say "here" on the next connection.
    await mock(page, (caps) => window.papayaChatMock.setHello(caps, { now: false }), HERE)
    const subs = () => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'thread.subscribe').length)
    const before = await subs()
    await page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-confirm').click()
    await expect.poll(subs).toBe(before + 1)
    expect(mints).toEqual([['POST', null]])
    await expect(page.locator('.chat-confirm')).toHaveCount(0)
    await expect(banner(page).getByRole('button', { name: 'Deny' })).toBeEnabled()
    // One approval: declined with a reply, exactly as the fixture expects.
    await input(page).fill('Use npm ci instead.')
    await input(page).press('Enter')
    await expect.poll(() => waitingId(page)).toBe('a_3')
    expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])
  })

  test('a refused mint leaves the action disabled with the reason', async ({ page }) => {
    await page.route('**/api/chat/session', (route) => route.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: 'This device is not enrolled.' }) }))
    await open(page, '10-requests', '&chat-caps=commandStatus,approval=confirm')
    await expect.poll(() => waitingId(page)).toBe('a_1')
    const before = await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'thread.subscribe').length)
    await page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-confirm').click()
    await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-confirm')).toBeDisabled()
    await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-gate')).toContainText('This device is not enrolled.')
    await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-confirm')).toBeDisabled()
    await page.waitForTimeout(500)
    expect(await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'thread.subscribe').length)).toBe(before)
  })

  test('another device, and paused: words, no action', async ({ page }) => {
    await open(page, '10-requests', '&chat-caps=commandStatus,approval=other_device')
    await expect.poll(() => waitingId(page)).toBe('a_1')
    await expect(banner(page)).toContainText('Approve from your phone or another enrolled device')
    await expect(page.locator('.chat-confirm')).toHaveCount(0)
    await open(page, '10-requests', '&chat-caps=commandStatus,approval=paused')
    await expect.poll(() => waitingId(page)).toBe('a_1')
    await expect(banner(page)).toContainText('Approvals are paused until an admin verifies a machine')
    await expect(page.locator('.chat-confirm')).toHaveCount(0)
  })
})

test('an answer whose outcome is unknown: the earlier answer is shown, a different decision is blocked', async ({ page }) => {
  await open(page, '10-requests')
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await mock(page, () => window.papayaChatMock.loseNextAck({ applied: false }))
  await banner(page).getByRole('button', { name: 'Allow' }).click()
  await expect(banner(page).locator('.chat-req-error')).toContainText('You answered “Allowed”.', { timeout: 15_000 })
  await expect(banner(page).getByRole('button', { name: 'Deny' })).toBeDisabled()
  await expect(banner(page).getByRole('button', { name: 'Allow' })).toBeEnabled()
  // The same answer again goes with the same id.
  await mock(page, () => window.papayaChatMock.refuseNext({ code: 'busy', error: 'test' }))
  await banner(page).getByRole('button', { name: 'Allow' }).click()
  const ids = (await responds(page)).map((c) => c.clientId)
  expect(ids.length).toBe(2)
  expect(ids[0]).toBe(ids[1])
})
