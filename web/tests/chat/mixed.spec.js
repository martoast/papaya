import { test, expect } from '@playwright/test'
import { resetSessions, newTab, runCommand, allTermText } from '../helpers.js'

// The normal start and a chat tab together (test build, &chat-shell=1):
// terminals and the chat coexist, and keys reach only the one in front.

test('a chat tab and a terminal tab work side by side through the normal start', async ({ page }) => {
  await resetSessions(page)
  await page.goto('/?chat-fixture=01-plain-answer&chat-realtime=0&chat-shell=1')
  const chatTab = page.locator('[data-tab-id="chat-fixture-01-plain-answer"]')
  await expect(chatTab).toBeVisible()
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)

  // A terminal opened through the real modal.
  await newTab(page, { name: 'term' })
  await runCommand(page, 'echo mixed-ok', 'mixed-ok')
  // Keys typed in the terminal stay there; the chat composer is untouched.
  await page.keyboard.type('zzz')
  expect(await page.locator('.chat-input').inputValue()).toBe('')

  // Back to the chat: its content is intact and typing goes to its composer.
  await chatTab.click()
  await expect(page.locator('.chat-row[data-type="assistant_message"] .chat-md')).toContainText('To force a deploy')
  await page.locator('.chat-input').fill('hello from chat')
  expect(await allTermText(page)).not.toContain('hello from chat')

  // A reload restores the terminal tab; the resync does not drop or break anything.
  await page.reload()
  await expect(page.locator('[data-tab-id]').filter({ hasText: 'term' })).toHaveCount(1)
})
