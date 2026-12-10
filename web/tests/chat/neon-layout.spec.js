import { test, expect } from '@playwright/test'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'
import { liveHub } from './live-hub.js'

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

  // Overflow menu: "Set a goal" comes first (the fixture has no shell, so it
  // adds no items of its own); Esc closes it and returns focus.
  const more = page.getByRole('button', { name: 'More options' })
  await expect(more).toBeVisible()
  {
    await more.click()
    const menu = page.getByRole('menu', { name: 'Chat options' })
    await expect(menu).toBeVisible()
    await expect(menu.getByRole('menuitem')).toHaveText(['Set a goal'])
    await page.keyboard.press('Escape')
    await expect(menu).toHaveCount(0)
    await expect(more).toBeFocused()
  }

  // Attach is muted until the hub switches attachments on; a tap says why.
  const attach = page.getByRole('button', { name: /^Attach file/ })
  if (await attach.count()) {
    await expect(attach).toHaveAttribute('data-off', 'true')
    await attach.click()
    await expect(page.locator('.chat-banner-error')).toContainText('Attaching files to a chat is not switched on yet')
    await page.locator('.chat-banner-error .chat-banner-close').click()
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

  test('phone new chat: empty greeting centred, first turn bottom-anchored', async ({ page }) => {
    await liveHub(page, {})
    await page.goto('/')
    await page.locator('aside.side').getByRole('button', { name: 'New chat' }).tap()
    const view = page.locator('.chat-host[data-chat-tab-id="chat:t_new1"]')
    await expect(view).toBeVisible()
    await expect(view.locator('.chat-empty')).toBeVisible()

    // Greeting sits in the vertical middle of the timeline scroll area.
    const emptyPos = await view.evaluate((root) => {
      const s = root.querySelector('.chat-scroll').getBoundingClientRect()
      const e = root.querySelector('.chat-empty-wrap').getBoundingClientRect()
      const c = root.querySelector('.chat-composer-area').getBoundingClientRect()
      return {
        vMidDiff: Math.abs(e.top + e.height / 2 - (s.top + s.height / 2)),
        hMidDiff: Math.abs(e.left + e.width / 2 - (s.left + s.width / 2)),
        composerTop: c.top,
      }
    })
    expect(emptyPos.vMidDiff).toBeLessThanOrEqual(24)
    expect(emptyPos.hMidDiff).toBeLessThanOrEqual(4)
    await page.waitForTimeout(200)
    await shot(page, 'empty-phone')

    await view.locator('.chat-input').fill('Hello')
    await view.getByRole('button', { name: 'Send' }).tap()
    await expect(view.locator('.chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()

    // Composer did not jump, and short conversation anchors to the bottom above the composer.
    const shortPos = await view.evaluate((root) => {
      const s = root.querySelector('.chat-scroll').getBoundingClientRect()
      const last = [...root.querySelectorAll('.chat-row')].at(-1).getBoundingClientRect()
      const c = root.querySelector('.chat-composer-area').getBoundingClientRect()
      return { gapBelow: s.bottom - last.bottom, composerTop: c.top }
    })
    expect(Math.abs(shortPos.composerTop - emptyPos.composerTop)).toBeLessThanOrEqual(2)
    expect(shortPos.gapBelow).toBeLessThanOrEqual(40)
    await page.waitForTimeout(200)
    await shot(page, 'short-phone')
  })
})

test('desktop new chat: empty state centred, header title matches sidebar, bottom-anchored through streaming and crossover, centred at 3 widths', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await liveHub(page, {})
  await page.goto('/')
  await page.locator('aside.side').getByRole('button', { name: 'New chat' }).click()
  const view = page.locator('.chat-host[data-chat-tab-id="chat:t_new1"]')
  await expect(view).toBeVisible()
  await expect(view.locator('.chat-empty')).toBeVisible()

  // Header title matches the sidebar row ("New chat · HH:MM", never "New thread").
  const sideTitle = (await page.locator('aside.side .nav-card[aria-current="page"] .nav-title').textContent()).trim()
  const headTitle = (await view.locator('.chat-header .chat-title').textContent()).trim()
  expect(headTitle).toBe(sideTitle)
  expect(headTitle).not.toBe('New thread')

  // Empty greeting is centred vertically and horizontally in the timeline area.
  const emptyBox = await view.evaluate((root) => {
    const s = root.querySelector('.chat-scroll').getBoundingClientRect()
    const e = root.querySelector('.chat-empty-wrap').getBoundingClientRect()
    const c = root.querySelector('.chat-composer-area').getBoundingClientRect()
    return {
      vMidDiff: Math.abs(e.top + e.height / 2 - (s.top + s.height / 2)),
      hMidDiff: Math.abs(e.left + e.width / 2 - (s.left + s.width / 2)),
      composerTop: c.top,
    }
  })
  expect(emptyBox.vMidDiff).toBeLessThanOrEqual(24)
  expect(emptyBox.hMidDiff).toBeLessThanOrEqual(4)
  await page.waitForTimeout(200)
  await shot(page, 'empty-desktop')

  // Send first message: composer does not jump, streaming stays bottom-anchored.
  await view.locator('.chat-input').fill('First question')
  await view.locator('.chat-input').press('Enter')
  await expect(view.locator('.chat-md', { hasText: 'Hello' })).toBeVisible()
  const duringStream = await view.evaluate((root) => {
    const s = root.querySelector('.chat-scroll')
    const sr = s.getBoundingClientRect()
    const last = [...root.querySelectorAll('.chat-row')].at(-1).getBoundingClientRect()
    return { scrollTop: s.scrollTop, gapBelow: sr.bottom - last.bottom }
  })
  expect(duringStream.scrollTop).toBe(0)
  expect(duringStream.gapBelow).toBeLessThanOrEqual(40)

  await expect(view.locator('.chat-md', { hasText: 'Hello! How can I help today?' })).toBeVisible()
  const afterFirst = await view.evaluate((root) => {
    const s = root.querySelector('.chat-scroll')
    const sr = s.getBoundingClientRect()
    const last = [...root.querySelectorAll('.chat-row')].at(-1).getBoundingClientRect()
    const c = root.querySelector('.chat-composer-area').getBoundingClientRect()
    return { scrollTop: s.scrollTop, gapBelow: sr.bottom - last.bottom, composerTop: c.top }
  })
  expect(afterFirst.scrollTop).toBe(0)
  expect(afterFirst.gapBelow).toBeLessThanOrEqual(40)
  expect(Math.abs(afterFirst.composerTop - emptyBox.composerTop)).toBeLessThanOrEqual(2)
  await page.waitForTimeout(200)
  await shot(page, 'short-desktop')

  // Grow the conversation one turn at a time past the viewport and assert no scroll jump at the crossover.
  let crossed = false
  for (let i = 2; i <= 12 && !crossed; i++) {
    const before = await view.evaluate((root) => {
      const s = root.querySelector('.chat-scroll')
      const rows = [...root.querySelectorAll('.chat-row')]
      const last = rows.at(-1)
      return {
        overflow: s.scrollHeight > s.clientHeight,
        lastKey: last.getAttribute('data-row-key'),
        lastBottom: last.getBoundingClientRect().bottom,
        scrollBottom: s.getBoundingClientRect().bottom,
      }
    })
    await view.locator('.chat-input').fill(`Turn ${i}: checking smooth bottom-anchored crossover with a multi-word prompt`)
    await view.locator('.chat-input').press('Enter')
    await expect.poll(() => view.locator('.chat-row[data-type="assistant_message"]').count(), { timeout: 10_000 }).toBe(i)
    await page.waitForTimeout(60)
    const after = await view.evaluate(
      (root, prevKey) => {
        const s = root.querySelector('.chat-scroll')
        const prev = root.querySelector(`[data-row-key="${CSS.escape(prevKey)}"]`)
        const last = [...root.querySelectorAll('.chat-row')].at(-1)
        const sent = [...root.querySelectorAll('.chat-row[data-type="user_message"], .chat-pending')].at(-1)
        return {
          overflow: s.scrollHeight > s.clientHeight,
          scrollTop: s.scrollTop,
          maxTop: s.scrollHeight - s.clientHeight,
          sentTop: sent ? sent.getBoundingClientRect().top - s.getBoundingClientRect().top : null,
          prevBottom: prev ? prev.getBoundingClientRect().bottom : null,
          lastBottom: last.getBoundingClientRect().bottom,
          scrollBottom: s.getBoundingClientRect().bottom,
        }
      },
      before.lastKey,
    )
    // 14-interface-feel rule 23 (and 12, Scroll 23): a new turn puts its
    // message 24 px from the top while following, clamped when the content
    // is too short to scroll that far. Short: the latest row sits right above
    // the composer; long enough: the sent message is 24 px from the top.
    if (!after.overflow) expect(Math.abs(after.scrollBottom - after.lastBottom)).toBeLessThanOrEqual(44)
    else expect(Math.abs(after.sentTop - 24) <= 2 || Math.abs(after.scrollTop - after.maxTop) <= 2, `sent at ${after.sentTop} px, scroll ${after.scrollTop}/${after.maxTop}`).toBe(true)
    if (!before.overflow && after.overflow) {
      crossed = true
      expect(Math.abs(after.scrollTop - after.maxTop)).toBeLessThanOrEqual(2)
      // The previous last row moved up. How far depends on the viewport: rule 23
      // puts the new message 24 px from the top, so on a tall viewport the
      // previous row travels most of the screen. No upper bound is asserted.
      expect(after.prevBottom).toBeLessThan(before.lastBottom)
    }
  }
  expect(crossed).toBe(true)

  // Assert column (timeline + composer) is centred in the main area at 3 widths,
  // and header content aligns to the main area's left padding (not the column).
  const checkCenter = async (expectedHeaderLeft) => {
    const m = await view.evaluate((root) => {
      const main = root.querySelector('.chat-main').getBoundingClientRect()
      const col = root.querySelector('.chat-column').getBoundingClientRect()
      const comp = root.querySelector('.chat-composer-area').getBoundingClientRect()
      const headIdent = root.querySelector('.chat-header .chat-head-ident').getBoundingClientRect()
      return {
        colWidth: col.width,
        compWidth: comp.width,
        colLeft: col.left - main.left,
        colRight: main.right - col.right,
        compLeft: comp.left - main.left,
        compRight: main.right - comp.right,
        headLeft: headIdent.left - main.left,
      }
    })
    expect(m.colWidth).toBeLessThanOrEqual(736.5)
    expect(m.compWidth).toBeLessThanOrEqual(736.5)
    expect(Math.abs(m.colLeft - m.colRight)).toBeLessThanOrEqual(2)
    expect(Math.abs(m.compLeft - m.compRight)).toBeLessThanOrEqual(2)
    expect(Math.abs(m.headLeft - expectedHeaderLeft)).toBeLessThanOrEqual(2)
  }

  // Width 1: 1280x800 with 256px sidebar open (main = 1024px)
  await checkCenter(20)

  // Width 2: 1906x900 with 256px sidebar open (main = 1650px, matches owner's screenshot)
  await page.setViewportSize({ width: 1906, height: 900 })
  await page.waitForTimeout(100)
  await checkCenter(20)

  // Width 3: 1440x800 with sidebar collapsed (main = 1440px, header padded 52px for reopen toggle)
  await page.setViewportSize({ width: 1440, height: 800 })
  await view.locator('.chat-header').click()
  await page.keyboard.press('Control+b')
  await expect(page.locator('body')).toHaveAttribute('data-side', 'closed')
  await page.waitForTimeout(100)
  await checkCenter(52)
})
