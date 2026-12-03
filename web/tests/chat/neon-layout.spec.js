import { test, expect } from '@playwright/test'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'

// Main-area T3 layout evidence & assertions (header, composer, timeline, phone cards).
// Writes screenshots to EVIDENCE_DIR (default test-results/neon-layout).

const DIR = process.env.EVIDENCE_DIR || 'test-results/neon-layout'
const PREFIX = process.env.SHOT_PREFIX || 'after'
mkdirSync(DIR, { recursive: true })

const open = (page, q) => page.goto(`/?chat-fixture=${q}&chat-realtime=0`)
const finished = (page) => expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished), { timeout: 20_000 }).toBe(true)
const shot = (page, name) => page.screenshot({ path: join(DIR, `${PREFIX}-${name}.png`) })

test.describe.configure({ mode: 'serial' })

test('desktop 1280x800: header, overflow menu, composer, and timeline', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })

  await open(page, '01-plain-answer')
  await finished(page)
  await page.waitForTimeout(500)
  await shot(page, 'desktop-01-plain-answer')

  // Overflow menu holds Voice, Full screen, Settings, Devices; Esc returns focus.
  const more = page.getByRole('button', { name: 'More options' })
  if (await more.count()) {
    await more.click()
    const menu = page.getByRole('menu', { name: 'Chat options' })
    await expect(menu).toBeVisible()
    await expect(menu.getByRole('menuitem')).toHaveText(['Voice', 'Full screen', 'Settings', 'Devices'])
    await page.keyboard.press('Escape')
    await expect(menu).toHaveCount(0)
    await expect(more).toBeFocused()
  }

  // Attach button disabled until attachments capability is granted.
  const attach = page.getByRole('button', { name: 'Attach file' })
  if (await attach.count()) {
    await expect(attach).toBeDisabled()
  }

  // Folded "Worked for" timeline view.
  await open(page, '02-tools-approval')
  await expect(page.locator('.chat-status-text')).toHaveText('Needs approval')
  await page.evaluate(() => window.papayaChatMock.send({ type: 'request.respond', requestId: 'q_1', decision: 'allow' }))
  await finished(page)
  await page.waitForTimeout(300)
  await shot(page, 'desktop-02-folded')

  // Pending approval card.
  await open(page, '10-requests')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.waitingFor?.requestId ?? null)).toBe('a_1')
  await page.waitForTimeout(300)
  await shot(page, 'desktop-10-approval')
})

test.describe('phone 390x844', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('phone layout: compact composer, full-width approval buttons, no horizontal scroll', async ({ page }) => {
    await open(page, '01-plain-answer')
    await finished(page)
    await page.waitForTimeout(500)
    await shot(page, 'phone-01-plain-answer')

    const overflow01 = await page.evaluate(() => document.scrollingElement.scrollWidth > document.scrollingElement.clientWidth)
    expect(overflow01).toBe(false)

    await open(page, '10-requests')
    await expect.poll(() => page.evaluate(() => window.papayaChatMock?.waitingFor?.requestId ?? null)).toBe('a_1')
    await page.waitForTimeout(300)
    await shot(page, 'phone-10-approval')

    const overflow10 = await page.evaluate(() => document.scrollingElement.scrollWidth > document.scrollingElement.clientWidth)
    expect(overflow10).toBe(false)

    // Approval buttons on phone are >= 44px tall.
    const small = await page.evaluate(() =>
      [...document.querySelectorAll('.chat-card .chat-req-actions button, .chat-banner-request .chat-req-actions button')]
        .filter((b) => b.getClientRects().length)
        .map((b) => b.getBoundingClientRect())
        .filter((r) => r.height < 43.5).length,
    )
    expect(small).toBe(0)
  })
})
