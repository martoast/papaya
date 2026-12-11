import { test, expect } from '@playwright/test'

// Forced stop against 12-force-stop.json, in the hub's shapes: the Force stop
// command is answered "accepted" for that process, and what happened arrives
// as thread events. Three runs: the process exits; the process had already
// ended; no exit within 15 s. The page's clock is Playwright's, so the 10 s
// before Force stop and the hub's 15 s are jumped over, not waited for.

const UNCONFIRMED =
  "Papaya asked the machine to stop the agent's process and got no confirmation that it ended. Nothing more is sent to that process."

const mock = (page, fn) => page.evaluate(fn)
const waitingFor = (page) => mock(page, () => (window.papayaChatMock?.waitingFor ? JSON.stringify({ type: window.papayaChatMock?.waitingFor.type, force: window.papayaChatMock?.waitingFor.force === true }) : null))
const input = (page) => page.locator('.chat-input')
const stopButton = (page) => page.getByRole('button', { name: 'Stop', exact: true })
const forceButton = (page) => page.getByRole('button', { name: 'Force stop' })
const stopping = (page) => page.locator('.chat-composer-actions .chat-btn', { hasText: 'Stopping…' })
const interruptRow = (page, text) => page.locator('.chat-row[data-type="interrupt"]', { hasText: text })
const noticeRow = (page, text) => page.locator('.chat-row[data-type="notice"]', { hasText: text })
const errorBanner = (page) => page.locator('.chat-composer .chat-banner-error, .chat-banner-error')

const waitFor = (page, type, force = false) => expect.poll(() => waitingFor(page)).toBe(JSON.stringify({ type, force }))

async function send(page, text) {
  await waitFor(page, 'message.send')
  await page.clock.fastForward(600) // past the 500 ms guard after the previous stop landed
  await input(page).fill(text)
  await input(page).press('Enter')
}

// Stop, then Force stop once it is offered (10 s later).
async function stopThenForce(page, n) {
  await waitFor(page, 'run.interrupt')
  await stopButton(page).click()
  await waitFor(page, 'run.interrupt', true)
  await expect(stopping(page)).toBeDisabled()
  // The hub has written the plain Stop's item (completed: it was ASKED for)
  // and the thread is stopping; the process has not ended. The row says a
  // stop was requested, the run's work is still live and unfolded, and
  // nothing claims it stopped.
  const asked = page.locator(`.chat-row[data-item-id="t_fs1/interrupt:o_${n === 3 ? 4 : n}"]`)
  await expect(asked).toHaveText('Stop requested')
  await expect(page.locator(`.chat-row[data-item-id="claude:tool:j${n}"]`)).toBeVisible()
  await expect(page.locator('.chat-row[data-type="interrupt"]', { hasText: /stopped/i })).toHaveCount(0)
  await expect(forceButton(page)).toHaveCount(0)
  await page.clock.fastForward(10_000)
  await forceButton(page).click()
}

test('Force stop: accepted, then the outcome from the thread: exited, already ended, not confirmed in 15 s', async ({ page }) => {
  await page.clock.install()
  await page.goto('/?chat-fixture=12-force-stop')

  // 1. Accepted, then the process exits: the run ends stopped, no error.
  await send(page, 'Run the long job.')
  await stopThenForce(page, 1)
  await expect(page.getByRole('button', { name: 'Send' })).toBeVisible()
  await expect(page.locator('.chat-fold', { hasText: 'You stopped' }).first()).toBeVisible()
  await expect(errorBanner(page)).toHaveCount(0)

  // 2. Accepted, then "that process already ended": the stop's row says it was
  // not needed, the notice says why, and the composer offers Stop again (the
  // thread is running again), which works.
  await send(page, 'Run it again.')
  await stopThenForce(page, 2)
  await expect(interruptRow(page, 'Force stop not needed: the process had already ended')).toBeVisible()
  await expect(noticeRow(page, 'that process already ended')).toBeVisible()
  await expect(interruptRow(page, /^Stopping…$/)).toHaveCount(0)
  await expect(stopButton(page)).toBeEnabled()
  await expect(errorBanner(page)).toHaveCount(0)
  await waitFor(page, 'run.interrupt')
  await page.clock.fastForward(600) // past the 500 ms guard of the replaced button
  await stopButton(page).click()
  await expect(page.getByRole('button', { name: 'Send' })).toBeVisible()

  // 3. Accepted, no exit within 15 s: the row stays "Force stopping…", the
  // composer keeps stopping; at 15 s the warning arrives. A second Force stop
  // is refused by the hub with the same words: they are shown, and the stage
  // stays with nothing more to press until the process ends.
  await send(page, 'One more time.')
  await stopThenForce(page, 3)
  await expect(interruptRow(page, 'Force stopping…')).toBeVisible()
  await expect(stopping(page)).toBeDisabled()
  await page.clock.fastForward(10_000)
  await expect(forceButton(page)).toBeEnabled()
  await expect(noticeRow(page, UNCONFIRMED)).toHaveCount(0)
  await page.clock.fastForward(5_100)
  await expect(noticeRow(page, UNCONFIRMED)).toBeVisible()
  await expect(interruptRow(page, 'Force stopping…')).toBeVisible()
  await page.evaluate((words) => window.papayaChatMock.refuseNext({ code: 'conflict', error: words }), UNCONFIRMED)
  await forceButton(page).click()
  await expect(errorBanner(page)).toContainText(UNCONFIRMED)
  await expect(stopping(page)).toBeDisabled()
  await page.clock.fastForward(5_000)
  await expect(forceButton(page)).toHaveCount(0)
  await expect(stopping(page)).toBeDisabled()
  // The process ends 25 s after the decision: the run ends stopped.
  await page.clock.fastForward(6_000)
  await expect(page.getByRole('button', { name: 'Send' })).toBeVisible()

  expect(await mock(page, () => window.papayaChatMock.mismatches)).toEqual([])
  expect(await mock(page, () => window.papayaChatMock?.finished)).toBe(true)
  // Two Force stops were sent in run 3; the second was refused, nothing else.
  const sent = await mock(page, () => window.papayaChatMock.received.filter((c) => c.type === 'run.interrupt').map((c) => c.force === true))
  expect(sent).toEqual([false, true, false, true, false, false, true, true])
})
