import { test, expect } from '@playwright/test'

// Package U4: the composer against 08-composer.json. Every command the
// composer sends must equal the fixture's _expect (the mock refuses anything
// else and records it in mismatches). Refused and unknown outcomes are driven
// with the mock's refuseNext and loseNextAck.

const open = (page, name = '08-composer') => page.goto(`/?chat-fixture=${name}&chat-realtime=0`)
const mock = (page, expr) => page.evaluate(expr)
const input = (page) => page.locator('.chat-input')
const waitingFor = (page) => mock(page, () => window.papayaChatMock.waitingFor?.type ?? null)
const noMismatches = async (page) => expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])

// Types text and presses Enter in one task, then reports what the next frame shows.
async function sendInOneFrame(page, text) {
  await input(page).fill(text)
  return page.evaluate(
    () =>
      new Promise((resolve) => {
        const ta = document.querySelector('.chat-input')
        const t0 = performance.now()
        ta.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
        requestAnimationFrame(() =>
          resolve({
            value: ta.value,
            // Pending, or already replaced by the committed row: shown once either way.
            shown: document.querySelectorAll('.chat-pending, .chat-row[data-type="user_message"]').length,
            ms: performance.now() - t0,
          }),
        )
      }),
  )
}

test('the whole composer flow sends exactly the fixture commands', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingFor(page)).toBe('message.send')

  // Send: the composer clears and the message shows in the same frame.
  const frame = await sendInOneFrame(page, 'Run the linter and tell me what it finds.')
  expect(frame.value).toBe('')
  expect(frame.shown).toBe(1)
  expect(frame.ms).toBeLessThan(150)
  // The committed message replaces the pending one.
  await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)
  await expect(page.locator('.chat-pending')).toHaveCount(0)

  // While it works the button says Queue; the queued message waits above the composer.
  await expect.poll(() => waitingFor(page)).toBe('message.send')
  await input(page).fill('Then fix what it finds.')
  await expect(page.getByRole('button', { name: 'Queue' })).toBeVisible()
  await page.getByRole('button', { name: 'Queue' }).click()
  await expect(page.locator('.chat-queue-item')).toContainText('Then fix what it finds.')
  await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)

  // Stop: stages, no focus taken, Force stop after 10 s.
  await expect.poll(() => waitingFor(page)).toBe('run.interrupt')
  await input(page).focus()
  await page.getByRole('button', { name: 'Stop' }).click()
  expect(await page.evaluate(() => document.activeElement?.className)).toContain('chat-input')
  const stopping = page.locator('.chat-composer-actions .chat-btn', { hasText: 'Stopping…' })
  await expect(stopping).toBeDisabled()
  await page.waitForTimeout(9000)
  await expect(page.getByRole('button', { name: 'Force stop' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Force stop' })).toBeEnabled({ timeout: 3000 })
  await page.getByRole('button', { name: 'Force stop' }).click()

  // The stop lands and the queued message runs; the answer arrives.
  await expect(page.locator('.chat-queue-item')).toHaveCount(0)
  await expect(page.locator('.chat-md', { hasText: 'Fixed the two warnings' })).toBeVisible()

  // Pickers.
  await expect.poll(() => waitingFor(page)).toBe('thread.set')
  await page.locator('.chat-pick-mode').selectOption('accept-edits')
  await expect.poll(() => mock(page, () => window.papayaChatMock.waitingFor?.model ?? null)).toBe('sonnet')
  await expect(page.locator('.chat-pick-mode')).toHaveValue('accept-edits')
  await page.locator('.chat-pick-model').selectOption('sonnet')
  await expect.poll(() => mock(page, () => window.papayaChatMock.finished)).toBe(true)
  await expect(page.locator('.chat-pick-model')).toHaveValue('sonnet')
  await noMismatches(page)
})

test('after a stop lands, the button in its place ignores clicks for 500 ms', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingFor(page)).toBe('message.send')
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect.poll(() => waitingFor(page)).toBe('message.send')
  await input(page).fill('Then fix what it finds.')
  await input(page).press('Enter')
  await expect.poll(() => waitingFor(page)).toBe('run.interrupt')
  await page.getByRole('button', { name: 'Stop' }).click()
  await page.getByRole('button', { name: 'Force stop' }).click({ timeout: 12_000 })
  // Type while it stops; Send appears when the stop lands, and an immediate click does nothing.
  await input(page).fill('too fast')
  await page.getByRole('button', { name: /^(Send|Queue)$/ }).click()
  await expect(input(page)).toHaveValue('too fast')
  expect(await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'message.send').length)).toBe(2)
})

test('a refused send puts the text back with the reason', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingFor(page)).toBe('message.send')
  await mock(page, () => window.papayaChatMock.refuseNext({ code: 'busy', error: 'The machine is busy.' }))
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect(input(page)).toHaveValue('Run the linter and tell me what it finds.')
  await expect(page.locator('.chat-banner-error')).toContainText('Not sent: The machine is busy.')
  await expect(page.locator('.chat-pending')).toHaveCount(0)
  // Sending again works and goes on with the fixture.
  await input(page).press('Enter')
  await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)
  await noMismatches(page)
})

test('an unknown outcome keeps the message, and Send again is answered by the receipt', async ({ page }) => {
  await open(page)
  await expect.poll(() => waitingFor(page)).toBe('message.send')
  await mock(page, () => window.papayaChatMock.loseNextAck({ applied: true }))
  await input(page).fill('Run the linter and tell me what it finds.')
  await input(page).press('Enter')
  await expect(input(page)).toHaveValue('')
  const row = page.locator('.chat-pending')
  await expect(row).toHaveCount(1)
  await expect(row).toContainText('May not have been sent.', { timeout: 15_000 })
  await expect(page.locator('.chat-banners')).toContainText('may not have been sent')
  await row.getByRole('button', { name: 'Send again' }).click()
  await expect(page.locator('.chat-pending')).toHaveCount(0)
  // Applied once: one message.send reached the fixture's expectation, and the retry carried the same clientId.
  const sends = await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'message.send').map((c) => c.clientId))
  expect(sends.length).toBe(2)
  expect(sends[0]).toBe(sends[1])
  await expect(page.locator('.chat-row[data-type="user_message"]')).toHaveCount(1)
  await noMismatches(page)
})

test('a draft survives a reload', async ({ page }) => {
  await open(page, '01-plain-answer')
  await input(page).fill('half a thought')
  await page.waitForTimeout(500)
  await page.reload()
  await expect(input(page)).toHaveValue('half a thought')
})

test('typing outside any control lands in the composer; arrow up recalls the last prompt', async ({ page }) => {
  await open(page, '01-plain-answer')
  await expect.poll(() => mock(page, () => window.papayaChatMock.finished)).toBe(true)
  await page.locator('.chat-scroll').focus()
  await page.keyboard.type('hi')
  await expect(input(page)).toHaveValue('hi')
  await input(page).fill('')
  await input(page).press('ArrowUp')
  await expect(input(page)).toHaveValue('How does the deploy script decide whether to rebuild?')
})

test('tooltips open after 600 ms and name the shortcut from the table', async ({ page }) => {
  await open(page, '01-plain-answer')
  await expect.poll(() => mock(page, () => window.papayaChatMock.finished)).toBe(true)
  await input(page).fill('x')
  await page.getByRole('button', { name: 'Send' }).hover()
  await page.waitForTimeout(300)
  await expect(page.locator('.chat-tip')).toBeHidden()
  await expect(page.locator('.chat-tip')).toBeVisible({ timeout: 1000 })
  await expect(page.locator('.chat-tip')).toHaveText(/^Send · (Enter|↩)$/)
})

test('the composer is labelled with the thread, and the placeholder says what to do', async ({ page }) => {
  await open(page, '01-plain-answer')
  await expect(input(page)).toHaveAttribute('aria-label', 'Message Robin')
  await expect(input(page)).toHaveAttribute('placeholder', 'Ask anything')
})

test('a sent message goes 24 px from the top of the timeline while following', async ({ page }) => {
  await open(page, 'big-400')
  await expect.poll(() => page.locator('.chat-row').count()).toBeGreaterThan(300)
  // No hub answer here: the ack is lost, so the pending row stays where it was placed.
  await mock(page, () => window.papayaChatMock.loseNextAck({ applied: false }))
  await input(page).fill('One more question.')
  await input(page).press('Enter')
  const row = page.locator('.chat-pending')
  await expect(row).toHaveCount(1)
  await expect
    .poll(() =>
      page.evaluate(() => {
        const el = document.querySelector('.chat-scroll')
        return Math.round(document.querySelector('.chat-pending').getBoundingClientRect().top - el.getBoundingClientRect().top)
      }),
    )
    .toBe(24)
})
