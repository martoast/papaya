// Usage limits in the composer and the model picker (src/chat/usage; the
// hub's internal/usage, as T3 Code shows them).
import { test, expect } from '@playwright/test'

const open = (page) => page.goto('/?chat-fixture=08-composer&chat-realtime=0')
const NOW = Date.now()
const HOUR = 3600000

const providers = [
  { machine: 'hub', driver: 'claude', account: 'claude', label: 'Claude', state: 'ready', models: [{ id: 'claude-opus-5-5', label: 'Opus 5.5', isDefault: true }] },
  { machine: 'hub', driver: 'codex', account: 'codex', label: 'Codex', state: 'ready', models: [{ id: 'gpt-5.5-codex', label: 'GPT-5.5 Codex', isDefault: true }] },
]
const usage = (weeklyUsed) => ({
  'machine:hub:claude': {
    checkedAt: NOW,
    windows: [
      { id: 'five_hour', kind: 'session', label: 'Session', usedPercent: 38, resetsAt: NOW + 2 * HOUR, windowMins: 300 },
      { id: 'seven_day', kind: 'weekly', label: 'Weekly', usedPercent: weeklyUsed, resetsAt: NOW + 72 * HOUR, windowMins: 10080 },
    ],
  },
  // A ChatGPT sign-in that reports no numbers: a link to ChatGPT's page.
  'machine:hub:codex': {
    checkedAt: NOW,
    windows: [],
    unavailable: { reason: 'unsupported', message: "ChatGPT does not tell Papaya this account's usage; see it on ChatGPT." },
    external: { label: 'ChatGPT usage', url: 'https://chatgpt.com/#settings/Usage' },
  },
})
const hello = (u) => ({ commandStatus: true, planMode: false, steer: false, queueEdit: true, attachments: false, approveHere: true, approval: 'here', models: ['opus'], providers, usage: u })

test('the composer and the picker show each account\'s usage', async ({ page }) => {
  await open(page)
  await page.evaluate((caps) => window.papayaChatMock.setHello(caps), hello(usage(85)))

  // Beside the model: the tightest window (the week, 15% left: low).
  const meter = page.locator('.chat-composer-usage')
  await expect(meter).toHaveText('15%')
  await expect(meter).toHaveClass(/is-low/)
  await expect(meter).toHaveAttribute('title', /Session 62% left \(resets in 2h\) · Weekly 15% left/)

  // The picker: every window of the selected account, and a meter per account.
  await page.locator('.chat-pick-model').click()
  const bars = page.locator('.chat-mp-usage')
  await expect(bars).toContainText('Session')
  await expect(bars).toContainText('62% left')
  await expect(bars).toContainText('15% left')
  await expect(page.locator('.chat-mp-rail .chat-usage-meter')).toHaveCount(1) // Claude only: GPT has no numbers
  await page.screenshot({ path: 'test-results/usage-picker.png' })
  await page.locator('.chat-mp-rail-btn', { hasText: 'GPT' }).click()
  const link = page.locator('.chat-mp-usage .chat-usage-external')
  await expect(link).toHaveText('ChatGPT usage ↗')
  await expect(link).toHaveAttribute('href', 'https://chatgpt.com/#settings/Usage')
  await expect(link).toHaveAttribute('rel', 'noopener noreferrer')
  await page.screenshot({ path: 'test-results/usage-chatgpt.png' })

  // A usage frame updates it live.
  await page.keyboard.press('Escape')
  await page.evaluate((u) => window.papayaChatMock.hubSend({ type: 'usage', usage: u }), usage(40))
  await expect(meter).toHaveText('60%')
  await expect(meter).toHaveClass(/is-ok/)
})

test('no usage, no meter', async ({ page }) => {
  await open(page)
  await page.evaluate((caps) => window.papayaChatMock.setHello(caps), hello(undefined))
  await expect(page.locator('.chat-pick-model')).toBeVisible()
  await expect(page.locator('.chat-composer-usage')).toHaveCount(0)
})
