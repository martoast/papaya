import { test, expect } from '@playwright/test'

// Thinking the agent does not disclose (14-undisclosed-thinking.json, the
// shape of a real run): while it runs, a quiet "Thinking…" with nothing to
// open; once the answer is there, no Thinking row and no work line.

test('undisclosed thinking: a quiet status while live, nothing left after the answer', async ({ page }) => {
  await page.clock.install()
  await page.goto('/?chat-fixture=14-undisclosed-thinking')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.waitingFor?.type ?? null)).toBe('message.send')
  await page.locator('.chat-input').fill('say hello')
  await page.locator('.chat-input').press('Enter')
  // While it thinks: the words, no disclosure arrow.
  const thinking = page.locator('.chat-row[data-type="reasoning"]')
  await expect(thinking).toContainText('Thinking…')
  await expect(thinking.locator('button, [aria-expanded]')).toHaveCount(0)
  await page.clock.fastForward(5000)
  await expect(page.locator('.chat-md', { hasText: 'What would you like to work on?' })).toBeVisible()
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)
  // After: no Thinking row, no work line with an arrow over nothing.
  await expect(page.locator('.chat-row[data-type="reasoning"]')).toHaveCount(0)
  await expect(page.locator('.chat-fold')).toHaveCount(0)
  await expect(page.locator('.chat-row')).toHaveCount(2)
})
