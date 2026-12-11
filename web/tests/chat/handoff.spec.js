import { test, expect } from '@playwright/test'

// Mid-chat switching (16-handoff.json, docs/chat/19-providers.md 19.8): the
// handoff divider, the "continues with" line while a switch waits for the
// next message, and which agent gave each answer.

test('handoff: dividers, the pending switch and a mark on each answer', async ({ page }) => {
  await page.clock.install()
  await page.goto('/?chat-fixture=16-handoff')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.waitingFor?.type ?? null)).toBe('message.send')

  // Before: one handoff, Claude's and GPT's answers marked, the switch waiting.
  const handoffs = page.locator('.chat-row[data-type="handoff"]')
  await expect(handoffs).toHaveCount(1)
  await expect(handoffs.first()).toContainText('Context handoff · Claude → GPT')
  const by = page.locator('.chat-by')
  await expect(by).toHaveText(['Claude · Opus 5.5', 'GPT-6 Astra'])
  await expect(by.nth(1)).toHaveAttribute('data-provider', 'openai')
  // The mark sits between the person's message and the answer.
  await expect(page.locator('.chat-timeline > li[data-item-id="u2"] + li')).toHaveClass(/chat-by/)
  await expect(page.locator('.chat-timeline > li.chat-by + li[data-type="assistant_message"]')).toHaveCount(2)
  const pending = page.locator('.chat-switch-pending')
  await expect(pending).toHaveText(/Continues with Claude · Opus 5\.5 on your next message/)
  // It is the last thing in the timeline.
  await expect(page.locator('.chat-timeline > li').last()).toHaveClass(/chat-switch-pending/)

  // The divider opens on what was handed over.
  await handoffs.first().getByRole('button').click()
  await expect(handoffs.first()).toContainText('The conversation so far (turn 1): 2 items carried over')

  // Send: the pending line goes, the second handoff waits, then is delivered.
  await page.locator('.chat-input').fill('what did GPT say?')
  await page.locator('.chat-input').press('Enter')
  await page.clock.fastForward(400)
  await expect(pending).toHaveCount(0)
  await expect(handoffs).toHaveCount(2)
  const second = handoffs.nth(1)
  await expect(second).toHaveAttribute('data-status', 'pending')
  await expect(second).toContainText('Handing over · GPT → Claude')
  await page.clock.fastForward(3000)
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)
  await expect(second).toHaveAttribute('data-status', 'completed')
  await expect(second).toContainText('Context handoff · GPT → Claude')
  await second.getByRole('button').click()
  await expect(second).toContainText('Only what Claude missed (turn 2): 3 items carried over, 2 left out to fit, 2 KB.')
  // The handoff comes before the message it went with.
  const ids = await page.locator('.chat-timeline > li[data-item-id]').evaluateAll((lis) => lis.map((li) => li.dataset.itemId))
  expect(ids.indexOf('h3')).toBe(ids.indexOf('u3') - 1)
  await expect(by).toHaveText(['Claude · Opus 5.5', 'GPT-6 Astra', 'Claude · Opus 5.5'])
})
