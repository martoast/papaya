import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

// The phone composer as T3's pill (18-mobile 18.5): one row while the text
// is short (+ · model · field · mic · send), the field full width on top with
// a 52 px control row once it passes ~1.5 lines, at most 4 lines. The model
// control is at the LEFT, right after + (the owner). The mode is in the
// chat's settings sheet, two taps away, with its "needs …" marking.

const DIR = process.env.EVIDENCE_DIR || 'test-results/phone-composer'
const LONG = 'Please look through the deploy scripts in this folder, tell me which ones still point at the old server, and suggest the smallest change that moves each of them to the new one without touching the database settings. '.repeat(2)
// A chat is in Auto unless a test asks otherwise; the permission control exists only outside Auto.
const threads = (permMode = 'auto') => [{ ...threadOf({ id: 't_a', name: 'Deploy', machine: 'node:a', cwd: '/home/dev/projects/site', model: 'claude-opus-5-5', permMode }), machineName: 'devbox' }]

function measure(page) {
  return page.evaluate(() => {
    const box = (sel) => document.querySelector(sel)?.getBoundingClientRect()
    const form = box('.chat-host[data-active="true"] .chat-composer')
    const input = box('.chat-host[data-active="true"] .chat-composer .chat-input')
    const plus = box('.chat-host[data-active="true"] .chat-comp-attach')
    const model = box('.chat-host[data-active="true"] .chat-model-btn')
    const send = box('.chat-host[data-active="true"] .chat-composer-actions button')
    const visible = (sel) => [...document.querySelectorAll(sel)].some((e) => e.getClientRects().length && e.getBoundingClientRect().width > 0)
    return {
      form: { left: form.left, right: form.right, width: form.width, top: form.top, bottom: form.bottom, radius: getComputedStyle(document.querySelector('.chat-host[data-active="true"] .chat-composer')).borderTopLeftRadius },
      input: { left: input.left, width: input.width, top: input.top, bottom: input.bottom, height: input.height },
      plus,
      model,
      send,
      selectsShown: visible('.chat-host[data-active="true"] .chat-pick-model') || visible('.chat-host[data-active="true"] .chat-pick-mode'),
      hScroll: document.scrollingElement.scrollWidth > document.scrollingElement.clientWidth,
    }
  })
}

async function openChat(page, hello = HELLO, permMode = 'auto') {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await liveHub(page, { threads: threads(permMode), hello })
  await page.goto('/')
  await page.locator('.ph-row', { hasText: 'Deploy' }).tap()
  await expect(page.locator('.chat-host[data-active="true"] [data-composer]')).toBeVisible()
}

for (const width of [390, 360]) {
  test.describe(`phone ${width}`, () => {
    test.use({ viewport: { width, height: 800 }, hasTouch: true, isMobile: true })

    test(`${width} px: one row when short, model right after +; a long draft expands (field on top, a 52 px control row); 4 lines at most`, async ({ page }) => {
      await openChat(page)
      const one = await measure(page)
      expect(one.selectsShown).toBe(false)
      expect(one.form.radius).toBe('27px')
      // One row: the field between the left controls and the send, all on one line.
      expect(one.input.left).toBeGreaterThan(one.model.right - 1)
      expect(Math.abs(one.plus.top + one.plus.height / 2 - (one.send.top + one.send.height / 2))).toBeLessThan(4)
      expect(one.model.left).toBeGreaterThanOrEqual(one.plus.right - 1) // model right after +
      expect(one.model.left - one.plus.right).toBeLessThan(8)
      expect(one.form.bottom - one.form.top).toBeLessThan(56)
      // The send is a 30 px circle in a 44 px target.
      expect(Math.round(one.send.width)).toBe(44)
      await page.screenshot({ path: `${DIR}/one-row-${width}.png` })

      await page.locator('.chat-host[data-active="true"] [data-composer]').fill(LONG)
      await expect(page.locator('.chat-host[data-active="true"] .chat-composer')).toHaveAttribute('data-expanded', 'true')
      await page.waitForTimeout(300)
      const big = await measure(page)
      expect(big.input.width).toBeGreaterThan(big.form.width - 20) // full width on top
      expect(big.plus.top).toBeGreaterThanOrEqual(big.input.bottom - 1) // controls beneath
      expect(big.model.left - big.plus.right).toBeLessThan(8) // still right after +
      expect(big.input.height).toBeLessThanOrEqual(4 * 22 + 20 + 1) // 4 lines, then scrolls
      await expect(page.locator('.chat-host[data-active="true"] .chat-model-name')).toBeVisible()
      expect(big.hScroll).toBe(false)
      await page.screenshot({ path: `${DIR}/expanded-${width}.png` })
      // Cleared: one row again.
      await page.locator('.chat-host[data-active="true"] [data-composer]').fill('')
      await expect(page.locator('.chat-host[data-active="true"] .chat-composer')).toHaveAttribute('data-expanded', 'false')
    })
  })
}

test.describe('phone settings sheet', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('the model control opens the chat settings: models grouped by provider, the mode with its marking; two taps to change the mode', async ({ page }) => {
    await openChat(page, { ...HELLO, approveHere: false, approval: 'enrol' }, 'supervised')
    await page.locator('.chat-host[data-active="true"] .chat-model-btn').tap()
    const sheet = page.getByRole('dialog', { name: 'Chat settings' })
    await expect(sheet).toBeVisible()
    await expect(sheet.locator('.sheet-grabber')).toBeVisible()
    await expect(sheet.locator('.chat-settings-provider')).toHaveText(['Claude'])
    await expect(sheet.getByRole('radiogroup', { name: 'Claude models' }).getByRole('radio', { checked: true })).toContainText('Opus 5.5')
    await expect(sheet.getByRole('radiogroup', { name: 'Permission mode' }).getByRole('radio')).toHaveText([/^Supervised/, /^Accept edits/, /^Auto/, /^Full access · needs this device enrolled/])
    for (const r of await sheet.getByRole('radio').all()) expect((await r.boundingBox()).height).toBeGreaterThanOrEqual(44)
    await page.screenshot({ path: 'test-results/phone-composer/sheet-390.png' })
    await sheet.getByRole('radio', { name: 'Accept edits' }).tap()
    await expect(sheet.getByRole('radio', { name: 'Accept edits' })).toHaveAttribute('aria-checked', 'true')
    await sheet.getByRole('button', { name: 'Done' }).tap()
    await expect(sheet).toHaveCount(0)
  })
})

test('desktop: the model and the mode sit at the left, right after +; nothing centred', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await liveHub(page, { threads: threads('supervised') })
  await page.goto('/')
  await page.locator('#side .nav-card', { hasText: 'Deploy' }).click()
  const view = page.locator('.chat-host[data-active="true"]')
  const plus = await view.locator('.chat-comp-attach').boundingBox()
  const model = await view.locator('.chat-pick-model-wrap').boundingBox()
  const mode = await view.locator('.chat-pick-mode-wrap').boundingBox()
  const form = await view.locator('.chat-composer').boundingBox()
  expect(model.x - (plus.x + plus.width)).toBeLessThan(12)
  expect(mode.x).toBeGreaterThan(model.x)
  expect(mode.x + mode.width).toBeLessThan(form.x + form.width / 2 + 40)
  await expect(view.locator('.chat-model-btn')).toBeHidden()
})

test('a chat in Auto has no permission control: none beside the model on desktop, none in the phone sheet', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await liveHub(page, { threads: threads() })
  await page.goto('/')
  await page.locator('#side .nav-card', { hasText: 'Deploy' }).click()
  const view = page.locator('.chat-host[data-active="true"]')
  await expect(view.locator('.chat-pick-model-wrap')).toBeVisible()
  await expect(view.locator('.chat-pick-mode-wrap')).toHaveCount(0)
  await expect(view.getByRole('radiogroup', { name: 'Permission mode' })).toHaveCount(0)
})
