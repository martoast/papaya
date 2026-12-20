import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// One message answered by its own model (composer/driver.js; Alex,
// 2026-12-19): with "This message only" on, a pick is not the chat's new
// default (no thread.set) but a chip; the next message carries it as
// message.send's driver, queued, and the chip goes.
const T0 = Date.now()

test('a model for this message only rides on the next message', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const hub = await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Builder', machine: 'node:a' }), machineName: 'hub', model: 'sonnet', updatedAt: T0 }] })
  await page.goto('/')
  await page.locator('#side .nav-card', { hasText: 'Builder' }).click()
  const host = page.locator('.chat-host[data-active="true"]')
  await host.getByRole('button', { name: 'This message only' }).click()
  await host.locator('.chat-pick-model').click()
  const opt = page.getByRole('option').filter({ hasText: /opus/i }).first()
  await opt.click()
  await expect(host.locator('.chat-once-chip')).toContainText('opus')
  expect(hub.commands.filter((c) => c.type === 'thread.set')).toEqual([])
  await host.locator('.chat-input').fill('think about this one')
  await host.locator('.chat-input').press('Enter')
  await expect.poll(() => hub.commands.filter((c) => c.type === 'message.send').map((c) => [c.text, c.mode, c.driver?.model])).toEqual([['think about this one', 'queue', 'opus']])
  await expect(host.locator('.chat-once-chip')).toHaveCount(0)
})
