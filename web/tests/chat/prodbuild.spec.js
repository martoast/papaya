import { test, expect } from '@playwright/test'
import { resetSessions, newTab, runCommand } from '../helpers.js'

// Against a production build (npm run build), served at PAPAYA_PROD_URL: the
// fixture query does nothing, the normal shell starts, and no chat test code
// or fixture is reachable.

test('a production build ignores ?chat-fixture and starts the normal shell', async ({ page }) => {
  await resetSessions(page)
  const requested = []
  // Assets only: the page's own address carries the query on purpose.
  page.on('request', (r) => r.resourceType() !== 'document' && requested.push(r.url()))
  for (const q of ['chat-fixture=01-plain-answer&chat-realtime=0', 'chat-fixture=big-5000', 'chat-fixture=01-plain-answer&chat-shell=1']) {
    await page.goto(`/?${q}`)
    // The normal start: the empty shell, from which a terminal opens.
    await expect(page.locator('#empty-state')).toBeVisible()
    await page.waitForTimeout(500)
    expect(await page.locator('.chat').count()).toBe(0)
    expect(await page.evaluate(() => ['papayaChatMock', 'papayaChatStats', 'papayaChatDev'].filter((k) => k in window))).toEqual([])
  }
  expect(requested.filter((u) => /devFixture|plain-answer|fixtures/.test(u))).toEqual([])
  await newTab(page, { name: 'prod' })
  await runCommand(page, 'echo prod-ok', 'prod-ok')
})
