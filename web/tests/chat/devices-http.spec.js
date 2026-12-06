import { test, expect } from '@playwright/test'
import { fakeHub, openFromMenu, CODE } from './devices-hub.js'

// A page that is not a secure context: plain HTTP on a tailnet name (mapped to
// the test server). The browser would not keep the Secure session cookie, so
// neither sensitive request may leave the page.
test.use({ baseURL: `http://papaya.test:${process.env.PAPAYA_TEST_PORT || 8099}`, launchOptions: { args: ['--host-resolver-rules=MAP papaya.test 127.0.0.1'] } })

test('neither the one-time code nor the confirmation request is sent; the HTTPS next step is said', async ({ page }) => {
  const hub = await fakeHub(page, { devices: [{ nodeId: 'nPHONE2', label: 'Phone', role: 'person', enrolledBy: 'owner@example.com', enrolledAt: 1 }] })
  await page.goto('/?chat-fixture=10-requests&chat-realtime=0&chat-caps=commandStatus,approval=confirm')
  expect(await page.evaluate(() => window.isSecureContext)).toBe(false)
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.waitingFor?.requestId ?? null)).toBe('a_1')
  // The card's Confirm it is you: refused here, with the reason.
  await page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-confirm').click()
  await expect(page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-gate')).toContainText('Approvals need Papaya over HTTPS')
  // Settings: the warning with the next step; the code cannot be submitted.
  await openFromMenu(page)
  const panel = page.locator('[data-modal="machines"]')
  await expect(panel.locator('.dev-warn')).toContainText('Open Papaya at its https:// address')
  await panel.locator('#dev-code-input').fill(CODE)
  await expect(panel.getByRole('button', { name: 'Enrol this device' })).toBeDisabled()
  await panel.locator('#dev-code-input').press('Enter')
  await page.waitForTimeout(300)
  expect(hub.calls.filter((c) => c[0] === 'PUT' || c[1] === '/api/chat/session')).toEqual([])
})
