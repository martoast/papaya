import { test, expect } from '@playwright/test'

// The phone composer (as T3's): the text field is the full-width first row;
// the controls (+, model, mode, mic, send) are a second row beneath it; the
// placeholder stays on one line; a long draft wraps at the field's width,
// not every two words. The mode can be chosen on a phone.

const open = (page) => page.goto('/?chat-fixture=01-plain-answer&chat-realtime=0')
const finished = (page) => expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished), { timeout: 20_000 }).toBe(true)
const LONG = 'Please look through the deploy scripts in this folder, tell me which ones still point at the old server, and suggest the smallest change that moves each of them to the new one without touching the database settings. '.repeat(2)

function measure(page) {
  return page.evaluate(() => {
    const box = (sel) => document.querySelector(sel)?.getBoundingClientRect()
    const form = box('.chat-composer')
    const input = box('.chat-composer .chat-input')
    const bar = box('.chat-composer-bar')
    const ta = document.querySelector('.chat-composer .chat-input')
    const mode = document.querySelector('.chat-pick-mode')
    const controls = [...document.querySelectorAll('.chat-composer-bar button, .chat-composer-bar select')].filter((e) => e.getClientRects().length).map((e) => e.getBoundingClientRect())
    return {
      form: { left: form.left, right: form.right, width: form.width },
      input: { left: input.left, right: input.right, top: input.top, bottom: input.bottom, width: input.width, height: input.height },
      bar: { top: bar.top, bottom: bar.bottom },
      lineHeight: parseFloat(getComputedStyle(ta).lineHeight),
      modeShown: !!mode && mode.getClientRects().length > 0 && mode.getBoundingClientRect().width > 20,
      controlsInside: controls.every((r) => r.left >= form.left - 0.5 && r.right <= form.right + 0.5),
      controlsBelow: controls.every((r) => r.top >= input.bottom - 1),
      hScroll: document.scrollingElement.scrollWidth > document.scrollingElement.clientWidth,
    }
  })
}

for (const width of [390, 360]) {
  test.describe(`phone ${width}`, () => {
    test.use({ viewport: { width, height: 800 }, hasTouch: true, isMobile: true })

    test(`${width} px: the field is the full-width first row, the controls a row beneath it; a long draft wraps at the field's width`, async ({ page }) => {
      await open(page)
      await finished(page)
      const empty = await measure(page)
      // The field spans the composer (minus its border).
      expect(empty.input.width).toBeGreaterThanOrEqual(empty.form.width - 4)
      // The placeholder is one line: the empty field is at most one line plus its padding.
      expect(empty.input.height).toBeLessThanOrEqual(empty.lineHeight + 24)
      expect(empty.controlsBelow).toBe(true)
      expect(empty.controlsInside).toBe(true)
      expect(empty.modeShown).toBe(true)
      expect(empty.hScroll).toBe(false)

      await page.locator('.chat-composer .chat-input').fill(LONG)
      await page.waitForTimeout(200)
      const long = await measure(page)
      expect(long.input.width).toBeGreaterThanOrEqual(long.form.width - 4)
      // At the field's width a line holds far more than two words: the draft
      // of ~75 words takes well under 20 lines (it would take ~37 at two words a line).
      const lines = await page.locator('.chat-composer .chat-input').evaluate((ta) => Math.round((ta.scrollHeight - 14) / parseFloat(getComputedStyle(ta).lineHeight)))
      expect(lines).toBeLessThan(20)
      expect(long.controlsBelow).toBe(true)
      expect(long.controlsInside).toBe(true)
      expect(long.hScroll).toBe(false)
      await page.screenshot({ path: `test-results/phone-composer-${width}.png` })
    })

    test(`${width} px: the mode is chosen on a phone, Full access marked when this device cannot approve`, async ({ page }) => {
      await open(page)
      await finished(page)
      const mode = page.locator('.chat-pick-mode')
      await expect(mode).toBeVisible()
      const box = await mode.boundingBox()
      expect(box.height).toBeGreaterThanOrEqual(44)
      const labels = await mode.locator('option').allTextContents()
      expect(labels).toContain('Supervised')
      expect(labels.some((l) => l.startsWith('Full access'))).toBe(true)
    })
  })
}
