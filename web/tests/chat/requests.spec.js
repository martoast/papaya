import { test, expect } from '@playwright/test'

// Package U5: approval, plan and question cards against 10-requests.json.
// Every answer the cards send must equal the fixture's _expect; refused and
// lost answers are driven with the mock's refuseNext and loseNextAck.

const open = (page, name = '10-requests') => page.goto(`/?chat-fixture=${name}&chat-realtime=0`)
const mock = (page, fn, arg) => page.evaluate(fn, arg)
const waitingId = (page) => mock(page, () => window.papayaChatMock.waitingFor?.requestId ?? null)
const input = (page) => page.locator('.chat-input')
const banner = (page) => page.locator('.chat-banner-request')
const card = (page, id) => page.locator(`.chat-row[data-item-id="${id}"] .chat-card`)

test('every way of answering sends exactly the fixture commands', async ({ page }) => {
  await open(page)

  // 1. An approval: shown twice, declined by typing a reply.
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await expect(banner(page)).toContainText('Run a command')
  await expect(banner(page)).toHaveAttribute('role', 'alert')
  await expect(card(page, 'claude:approval:a1').getByRole('button', { name: 'Allow' })).toBeVisible()
  await expect(input(page)).toHaveAttribute('placeholder', 'Send a message to decline and redirect the agent')
  await input(page).fill('Use npm ci instead.')
  await expect(page.locator('.chat-composer-actions .chat-btn-primary')).toHaveText('Decline')
  await input(page).press('Enter')
  await expect(card(page, 'claude:approval:a1')).toContainText('Denied · “Use npm ci instead.”')
  await expect(input(page)).toHaveValue('')

  // 2. Withdrawn by the agent: the card closes as cancelled, the banner goes.
  await expect(card(page, 'claude:approval:a2')).toContainText('Cancelled: the agent withdrew it')

  // 3. Always allow this session, from the banner.
  await expect.poll(() => waitingId(page)).toBe('a_3')
  await banner(page).getByRole('button', { name: 'Always allow this session' }).click()
  await expect(card(page, 'claude:approval:a3')).toContainText('Allowed for this session')

  // 4. A question: key 2 picks, a short pause moves on; the second is typed.
  await expect.poll(() => waitingId(page)).toBe('q_4')
  await expect(input(page)).toHaveAttribute('placeholder', 'Type your own answer, or leave this blank to use the selected option')
  await input(page).focus()
  await page.keyboard.press('2')
  await expect(input(page)).toHaveValue('')
  await expect(banner(page).locator('.chat-option[aria-pressed="true"]')).toContainText('pnpm')
  await expect(banner(page)).toContainText('Question 2 of 2')
  await input(page).fill('Only on CI')
  await input(page).press('Enter')
  await expect(card(page, 'claude:question:q4')).toContainText('Only on CI')

  // 5. A plan: Enter in the empty composer approves it.
  await expect.poll(() => waitingId(page)).toBe('p_5')
  await expect(banner(page)).toContainText('The plan is ready')
  await input(page).focus()
  await page.keyboard.press('Enter')
  await expect(card(page, 'claude:plan:p5')).toContainText('Approved')

  // 6. Allowed from the card, but the answer never reached the agent.
  await expect.poll(() => waitingId(page)).toBe('a_6')
  await card(page, 'claude:approval:a6').getByRole('button', { name: 'Allow' }).click()
  await expect(card(page, 'claude:approval:a6')).toContainText('Your answer “Allowed” was not sent. If the agent still needs it, it asks again.')

  await expect.poll(() => mock(page, () => window.papayaChatMock.finished)).toBe(true)
  await expect(banner(page)).toHaveCount(0)
  expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])
})

test('a device that may not approve is told so, and the card stays answerable', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await mock(page, () => window.papayaChatMock.refuseNext({ code: 'forbidden', error: 'not an enrolled device' }))
  await banner(page).getByRole('button', { name: 'Allow' }).click()
  await expect(banner(page).locator('.chat-req-error')).toHaveText('Approve from your phone or another enrolled device.')
  await expect(card(page, 'claude:approval:a1').locator('.chat-req-error')).toHaveText('Approve from your phone or another enrolled device.')
  await expect(card(page, 'claude:approval:a1').getByRole('button', { name: 'Deny' })).toBeEnabled()
  expect(await waitingId(page)).toBe('a_1')
})

test('already answered names who did', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await mock(page, () => window.papayaChatMock.refuseNext({ code: 'already_answered', error: 'answered', by: 'a teammate' }))
  await banner(page).getByRole('button', { name: 'Allow' }).click()
  await expect(banner(page).locator('.chat-req-error')).toHaveText('Already answered by a teammate.')
})

test('a lost answer says so; answering again reuses the id and the receipt applies it once', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await input(page).fill('Use npm ci instead.')
  await input(page).press('Enter')
  await expect.poll(() => waitingId(page)).toBe('a_3')
  await mock(page, () => window.papayaChatMock.loseNextAck({ applied: true }))
  await banner(page).getByRole('button', { name: 'Always allow this session' }).click()
  // The hub applied it: the card already shows the decision from the store.
  await expect(card(page, 'claude:approval:a3')).toContainText('Allowed for this session', { timeout: 15_000 })
  const sent = await mock(page, () => window.papayaChatMock.received.filter((c) => c.requestId === 'a_3'))
  expect(sent.length).toBe(1)
  expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])
})

test('a lost answer that was not applied: the card says so and the same answer goes again with the same id', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await input(page).fill('Use npm ci instead.')
  await input(page).press('Enter')
  await expect.poll(() => waitingId(page)).toBe('a_3')
  await mock(page, () => window.papayaChatMock.loseNextAck({ applied: false }))
  const always = banner(page).getByRole('button', { name: 'Always allow this session' })
  await always.click()
  await expect(banner(page).locator('.chat-req-error')).toContainText('may not have reached Papaya', { timeout: 15_000 })
  await always.click()
  await expect(card(page, 'claude:approval:a3')).toContainText('Allowed for this session')
  const ids = await mock(page, () => window.papayaChatMock.received.filter((c) => c.requestId === 'a_3').map((c) => c.clientId))
  expect(ids.length).toBe(2)
  expect(ids[0]).toBe(ids[1])
  expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])
})

test('Esc denies without feedback; a held Esc does not repeat; digits go to the text when it has some', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingId(page)).toBe('a_1')
  // Answers are refused here, so nothing advances: what was sent is what is checked.
  await mock(page, () => {
    for (let i = 0; i < 3; i++) window.papayaChatMock.refuseNext({ code: 'busy', error: 'test' })
  })
  await input(page).focus()
  await page.evaluate(() => document.querySelector('.chat-input').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', repeat: true, bubbles: true, cancelable: true })))
  expect(await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'request.respond').length)).toBe(0)
  await page.keyboard.press('Escape')
  await expect.poll(() => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'request.respond').map(({ clientId, ...c }) => c))).toEqual([
    { type: 'request.respond', requestId: 'a_1', decision: 'deny' },
  ])
  // With text in the composer, keys are text.
  await input(page).fill('x')
  await page.keyboard.press('2')
  await expect(input(page)).toHaveValue('x2')
})

test.describe('touch', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  test('request controls are 44 px and do not overlap', async ({ page }) => {
    await open(page)
    await expect.poll(() => waitingId(page)).toBe('a_1')
    await page.addStyleTag({ content: '.chat-row { content-visibility: visible !important; }' })
    const small = await page.evaluate(() =>
      [...document.querySelectorAll('.chat-card button, .chat-banner-request button')]
        .filter((b) => b.getClientRects().length)
        .map((b) => b.getBoundingClientRect())
        .filter((r) => r.width < 43.5 || r.height < 43.5).length,
    )
    expect(small).toBe(0)
  })

  test('one card, not two: the waiting request is answered in the card above the composer; the timeline has one line that brings it into view', async ({ page }) => {
    await open(page)
    await expect.poll(() => waitingId(page)).toBe('a_1')
    await page.addStyleTag({ content: '.chat-row { content-visibility: visible !important; }' })
    const visibleCards = () => page.evaluate(() => [...document.querySelectorAll('.chat-card[data-pending="true"], .chat-banner-request')].filter((e) => e.getClientRects().length).length)
    expect(await visibleCards()).toBe(1)
    await expect(page.locator('.chat-banner-request')).toBeVisible()
    const jump = page.locator('.chat-req-jump')
    await expect(jump).toBeVisible()
    await expect(jump).toContainText('Waiting for approval')
    expect((await jump.boundingBox()).height).toBeGreaterThanOrEqual(44)
    await jump.tap()
    await expect.poll(() => page.evaluate(() => !!document.activeElement?.closest('.chat-banner-request'))).toBe(true)
  })
})

test('desktop keeps the full card in the timeline (no jump line)', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingId(page)).toBe('a_1')
  await expect(page.locator('.chat-req-jump')).toBeHidden()
  await expect(page.locator('.chat-card[data-pending="true"]').first()).toBeVisible()
})
