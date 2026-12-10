import { test, expect } from '@playwright/test'

// The review of df28b53 (docs/chat/reviews/chat-ui-df28b53.md): unknown sends
// reconciled, never resent; closed threads keep nothing actionable; the
// composer promises only what it does; plan mode gated.

const open = (page, name, extra = '') => page.goto(`/?chat-fixture=${name}&chat-realtime=0${extra}`)
const mock = (page, fn, arg) => page.evaluate(fn, arg)
const input = (page) => page.locator('.chat-input')
const sends = (page) => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'message.send'))
const pending = (page) => page.locator('.chat-pending')

async function sendUnknown(page, opts) {
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.type ?? null)).toBe('message.send')
  await mock(page, (o) => window.papayaChatMock.loseNextAck(o), opts)
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect(pending(page)).toHaveCount(1)
}

// Without commandStatus: a hello that grants only approveHere.
const NO_STATUS = '&chat-caps=approveHere'

test.describe('unknown sends: without commandStatus', () => {
  test('the attempt stays uncertain; no resend, no edit; a copy can be kept and the attempt stays', async ({ page }) => {
    await open(page, '08-composer', NO_STATUS)
    await sendUnknown(page, { applied: false })
    await expect(pending(page)).toContainText('May not have been sent.', { timeout: 15_000 })
    await expect(pending(page).getByRole('button', { name: /Send again|Edit|Retry/ })).toHaveCount(0)
    await pending(page).getByRole('button', { name: 'Keep as draft copy' }).click()
    await expect(input(page)).toHaveValue('Run the linter and tell me what it finds.')
    await expect(pending(page)).toContainText('Copy kept in the composer.')
    await expect(pending(page)).toHaveCount(1)
    expect((await sends(page)).length).toBe(1)
  })

  test('a late ack settles it', async ({ page }) => {
    await open(page, '08-composer', NO_STATUS)
    await sendUnknown(page, { applied: true })
    await expect(pending(page)).toContainText('May not have been sent.', { timeout: 15_000 })
    await mock(page, () => window.papayaChatMock.releaseLostAcks())
    await expect(pending(page)).toHaveCount(0)
    await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)
    expect((await sends(page)).length).toBe(1)
  })

  test('the unresolved attempt and its client id survive a reload', async ({ page }) => {
    await open(page, '08-composer', NO_STATUS)
    await sendUnknown(page, { applied: false })
    await expect(pending(page)).toContainText('May not have been sent.', { timeout: 15_000 })
    const id = (await sends(page))[0].clientId
    await page.reload()
    await expect(pending(page)).toContainText('Run the linter and tell me what it finds.')
    await expect(pending(page)).toContainText('May not have been sent.')
    expect(await page.evaluate(() => JSON.parse(localStorage.getItem('papaya.chat.outbox.v1')).map((e) => e.clientId))).toEqual([id])
  })
})

// The pilot's hello (the default in the test build): commandStatus true.
test.describe('unknown sends: with commandStatus', () => {
  test('applied: the hub\'s stored ack settles it, nothing is resent', async ({ page }) => {
    await open(page, '08-composer', '')
    await sendUnknown(page, { applied: true })
    await expect(pending(page)).toHaveCount(0, { timeout: 15_000 })
    const statuses = await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'command.status'))
    expect(statuses.length).toBe(1)
    expect((await sends(page)).length).toBe(1)
  })

  test('confirmed not delivered (a stored refusal): the text comes back with the reason', async ({ page }) => {
    await open(page, '08-composer', '')
    await sendUnknown(page, { refused: { code: 'busy', error: 'The machine was busy.' } })
    await expect(pending(page)).toHaveCount(0, { timeout: 15_000 })
    await expect(input(page)).toHaveValue('Run the linter and tell me what it finds.')
    await expect(page.locator('.chat-banner-error')).toContainText('Not sent: The machine was busy.')
    expect((await sends(page)).length).toBe(1)
  })

  test('no receipt (never arrived, or expired): uncertain, said so; only then Send again and Edit', async ({ page }) => {
    await open(page, '08-composer', '')
    await sendUnknown(page, { applied: false })
    await expect(pending(page)).toContainText('Papaya has no record of it any more.', { timeout: 15_000 })
    expect(await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'command.status').length)).toBe(1)
    // Edit takes the text back and drops the attempt.
    await pending(page).getByRole('button', { name: 'Edit' }).click()
    await expect(pending(page)).toHaveCount(0)
    await expect(input(page)).toHaveValue('Run the linter and tell me what it finds.')
    expect((await sends(page)).length).toBe(1)
  })

  test('no receipt, then Send again: a new message with a new id', async ({ page }) => {
    await open(page, '08-composer', '')
    await sendUnknown(page, { applied: false })
    await expect(pending(page).getByRole('button', { name: 'Send again' })).toBeVisible({ timeout: 15_000 })
    await pending(page).getByRole('button', { name: 'Send again' }).click()
    await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)
    const ids = (await sends(page)).map((c) => c.clientId)
    expect(ids.length).toBe(2)
    expect(ids[0]).not.toBe(ids[1])
    expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])
  })

  test('an expired receipt after a reload: uncertain', async ({ page }) => {
    await open(page, '08-composer', '')
    await sendUnknown(page, { applied: true })
    await page.reload()
    // A fresh mock holds no receipts: as after the 24 h expiry.
    await expect(pending(page)).toContainText('Papaya has no record of it any more.', { timeout: 15_000 })
  })
})

test('a closed thread: no pending material, no live control, zero commands from any path', async ({ page }) => {
  await open(page, '08-composer', NO_STATUS)
  await sendUnknown(page, { applied: false })
  await expect(pending(page)).toContainText('May not have been sent.', { timeout: 15_000 })
  await input(page).fill('a draft')
  await page.locator('.chat-pick-mode').focus()
  const before = await mock(page, () => window.papayaChatMock.received.length)
  await mock(page, () => window.papayaChatMock.hubSend({ type: 'thread.closed', threadId: 't_demo1', code: 'forbidden' }))
  await expect(page.locator('.chat-closed')).toHaveText('You no longer have access to this thread.')
  await expect(pending(page)).toHaveCount(0)
  await expect(page.locator('.chat-banner-warn')).toHaveCount(0)
  await expect(page.locator('.chat-pick-model')).toBeDisabled()
  await expect(page.locator('.chat-pick-mode')).toBeDisabled()
  await expect(input(page)).toBeDisabled()
  await expect(page.getByRole('button', { name: 'Stop' })).toHaveCount(0)
  // Keyboard paths: Enter, the stop and model shortcuts, digits, Esc.
  await page.locator('body').click({ position: { x: 5, y: 5 } })
  for (const key of ['Enter', 'Control+.', 'Control+Shift+M', '1', 'Escape']) await page.keyboard.press(key)
  await page.evaluate(() => {
    const sel = document.querySelector('.chat-pick-mode')
    sel.value = 'auto'
    sel.dispatchEvent(new Event('change', { bubbles: true }))
  })
  // A late ack for the dropped attempt changes nothing.
  await mock(page, () => window.papayaChatMock.releaseLostAcks())
  await page.waitForTimeout(300)
  await expect(pending(page)).toHaveCount(0)
  const after = await mock(page, (b) => window.papayaChatMock.received.slice(b).filter((c) => c.type !== 'ping'), before)
  expect(after).toEqual([])
})

test('plan mode is offered only when the hub serves it', async ({ page }) => {
  await open(page, '01-plain-answer')
  expect(await page.locator('.chat-pick-mode option').allTextContents()).toEqual(['Supervised', 'Accept edits', 'Auto', 'Full access'])
  await open(page, '01-plain-answer', '&chat-caps=planMode')
  // This hello grants planMode but not approving here: Full access says where it can come from.
  expect(await page.locator('.chat-pick-mode option').allTextContents()).toEqual(['Supervised', 'Accept edits', 'Auto', 'Full access · from an enrolled device', 'Plan'])
})

test('waiting states emit what the composer says: Decline sends request.respond, never message.send', async ({ page }) => {
  await open(page, '10-requests')
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.requestId ?? null)).toBe('a_1')
  await input(page).fill('Use npm ci instead.')
  await expect(page.locator('.chat-composer-actions .chat-btn-primary')).toHaveText('Decline')
  await input(page).press('Enter')
  await expect.poll(() => mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'request.respond').length)).toBe(1)
  expect((await sends(page)).length).toBe(0)
})

test('the jump control names queued messages below', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 400 })
  await open(page, '08-composer')
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.type ?? null)).toBe('message.send')
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.type ?? null)).toBe('message.send')
  await input(page).fill('Then fix what it finds.')
  await input(page).press('Enter')
  await expect(page.locator('.chat-queue-item')).toHaveCount(1)
  // Make the timeline scroll, then leave the end.
  await page.evaluate(() => {
    const col = document.querySelector('.chat-column')
    const pad = document.createElement('div')
    pad.style.height = '2000px'
    col.prepend(pad)
    const el = document.querySelector('.chat-scroll')
    el.scrollTop = 0
    el.dispatchEvent(new Event('scroll'))
  })
  await expect(page.locator('.chat-jump')).toHaveText('Scroll to end · 1 queued')
})

test('screen readers hear sends, stops and the connection', async ({ page }) => {
  await open(page, '08-composer')
  // Everything written into the chat's live regions, in order.
  await expect(page.locator('.chat [aria-live="polite"]')).toHaveCount(2)
  await page.evaluate(() => {
    window.heard = []
    const obs = new MutationObserver(() => {
      for (const r of document.querySelectorAll('.chat [aria-live="polite"]')) {
        const t = r.textContent
        if (t && window.heard.at(-1) !== t) window.heard.push(t)
      }
    })
    for (const r of document.querySelectorAll('.chat [aria-live="polite"]')) obs.observe(r, { childList: true, characterData: true, subtree: true })
  })
  const heard = () => page.evaluate(() => window.heard.join('|'))
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.type ?? null)).toBe('message.send')
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect.poll(heard).toMatch(/Sending|Sent/)
  await expect.poll(() => mock(page, () => window.papayaChatMock?.waitingFor?.type ?? null)).toBe('message.send')
  await input(page).fill('Then fix what it finds.')
  await input(page).press('Enter')
  await expect.poll(heard).toMatch(/Queued|Sent/)
  await page.getByRole('button', { name: 'Stop' }).click()
  await expect.poll(heard).toContain('Stopping')
  await mock(page, () => window.papayaChatMock.hubDrop())
  await expect.poll(heard).toMatch(/Reconnecting|Connected again/)
  await expect.poll(heard, { timeout: 10_000 }).toContain('Connected again')
})
