import { test, expect } from '@playwright/test'
import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'

// Recorded interface evidence for the review (14.12, 12 Part 5): screenshots,
// a motion recording, and measured results for keyboard, focus, reduced
// motion and 200% zoom. Writes to EVIDENCE_DIR (default
// test-results/evidence): PNGs, motion.webm and results.json, each result
// with its viewport, input method and motion setting.

const DIR = process.env.EVIDENCE_DIR || 'test-results/evidence'
mkdirSync(DIR, { recursive: true })
const results = []
const record = (r) => {
  results.push(r)
  writeFileSync(join(DIR, 'results.json'), JSON.stringify(results, null, 2) + '\n')
}

const open = (page, q) => page.goto(`/?chat-fixture=${q}${q.includes('realtime') ? '' : '&chat-realtime=0'}`)
const finished = (page) => expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished), { timeout: 20_000 }).toBe(true)
async function approve02(page) {
  await expect(page.locator('.chat-status-text')).toHaveText('Needs approval')
  await page.evaluate(() => window.papayaChatMock.send({ type: 'request.respond', requestId: 'q_1', decision: 'allow' }))
  await finished(page)
}
const shot = (page, name) => page.screenshot({ path: join(DIR, `${name}.png`) })

test.describe.configure({ mode: 'serial' })

test('screenshots: desktop 1280 x 800, mouse, motion allowed', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  for (const name of ['01-plain-answer', '06-long-stream', '07-more-items', '09-hostile-markdown']) {
    await open(page, name)
    await finished(page)
    await page.waitForTimeout(700)
    await shot(page, `desktop-${name}`)
  }
  await open(page, '02-tools-approval')
  await approve02(page)
  await page.waitForTimeout(300)
  await shot(page, 'desktop-02-folded')
  await page.locator('.chat-fold .chat-toggle').click()
  await page.locator('.chat-group .chat-toggle').first().click()
  await page.waitForTimeout(300)
  await shot(page, 'desktop-02-unfolded')
  record({ check: 'screenshots', viewport: '1280x800', input: 'mouse', motion: 'no-preference', files: ['desktop-01-plain-answer.png', 'desktop-02-folded.png', 'desktop-02-unfolded.png', 'desktop-06-long-stream.png', 'desktop-07-more-items.png', 'desktop-09-hostile-markdown.png'] })
})

test.describe('narrow touch', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  test('screenshots: 390 x 844, touch, motion allowed', async ({ page }) => {
    await open(page, '06-long-stream')
    await finished(page)
    await page.waitForTimeout(700)
    await shot(page, 'touch-06-long-stream')
    await open(page, '02-tools-approval')
    await approve02(page)
    await page.locator('.chat-fold .chat-toggle').tap()
    await page.waitForTimeout(300)
    await shot(page, 'touch-02-unfolded')
    record({ check: 'screenshots', viewport: '390x844', input: 'touch (coarse pointer)', motion: 'no-preference', files: ['touch-06-long-stream.png', 'touch-02-unfolded.png'] })
  })
})

test('narrow reflow at device scale 2: 640 x 400 CSS px (pixel density, not zoom)', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 640, height: 400 }, deviceScaleFactor: 2 })
  const page = await ctx.newPage()
  const out = {}
  for (const name of ['06-long-stream', '08-composer']) {
    await open(page, name)
    if (name === '06-long-stream') await finished(page)
    await page.waitForTimeout(500)
    out[name] = await page.evaluate(() => {
      const se = document.scrollingElement
      const composer = document.querySelector('.chat-composer')?.getBoundingClientRect()
      const pre = document.querySelector('.chat-code-pre')
      const table = document.querySelector('.chat-table-wrap')
      return {
        pageScrollsSideways: se.scrollWidth > se.clientWidth,
        composerInView: composer ? composer.bottom <= innerHeight && composer.top >= 0 : null,
        codeScrollsInside: pre ? pre.scrollWidth > pre.clientWidth : null,
        tableInsideColumn: table ? table.getBoundingClientRect().right <= innerWidth : null,
      }
    })
    await shot(page, `zoom200-${name}`)
  }
  await ctx.close()
  expect(out['06-long-stream'].pageScrollsSideways).toBe(false)
  expect(out['08-composer'].pageScrollsSideways).toBe(false)
  expect(out['08-composer'].composerInView).toBe(true)
  record({ check: 'reflow at 640x400 CSS px, device scale 2 (pixel density only, not browser zoom)', viewport: '640x400 CSS px, deviceScaleFactor 2 (1280x800 device px)', input: 'none', motion: 'no-preference', observed: out, files: ['zoom200-06-long-stream.png', 'zoom200-08-composer.png'] })
})

test('200% zoom, as the browser does it: CSS zoom 2 on the root at 1280 x 800', async ({ page }) => {
  // Playwright cannot press the browser's own zoom control. Chromium's CSS
  // zoom on the root element lays the page out at half the CSS width, the
  // way page zoom does, and keeps device pixels unchanged (unlike the device
  // scale check above, which only changes pixel density at a 640 px width).
  await page.setViewportSize({ width: 1280, height: 800 })
  const out = {}
  for (const name of ['06-long-stream', '08-composer']) {
    await open(page, name)
    if (name === '06-long-stream') await finished(page)
    await page.addStyleTag({ content: 'html { zoom: 2 }' })
    await page.waitForTimeout(500)
    out[name] = await page.evaluate(() => {
      const se = document.scrollingElement
      const composer = document.querySelector('.chat-composer')?.getBoundingClientRect()
      const column = document.querySelector('.chat-column')?.getBoundingClientRect()
      return {
        layoutWidthCssPx: Math.round(document.documentElement.getBoundingClientRect().width),
        pageScrollsSideways: se.scrollWidth > se.clientWidth,
        composerInView: composer ? composer.bottom <= innerHeight + 1 && composer.top >= 0 : null,
        columnInsideWindow: column ? column.right <= innerWidth + 1 : null,
      }
    })
    await shot(page, `cssZoom200-${name}`)
  }
  record({ check: '200% zoom (CSS zoom 2 on the root)', viewport: '1280x800, CSS zoom 2', input: 'none', motion: 'no-preference', observed: out, files: ['cssZoom200-06-long-stream.png', 'cssZoom200-08-composer.png'] })
  expect(out['06-long-stream'].pageScrollsSideways).toBe(false)
  expect(out['08-composer'].pageScrollsSideways).toBe(false)
})

test('keyboard and focus: 1280 x 800, keyboard only', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await open(page, '02-tools-approval')
  await approve02(page)
  // Tab from the page start through everything; note what each stop is.
  await page.locator('body').click({ position: { x: 5, y: 5 } })
  const stops = []
  for (let i = 0; i < 80; i++) {
    await page.keyboard.press('Tab')
    const s = await page.evaluate(() => {
      const el = document.activeElement
      if (!el || !el.closest('.chat')) return null
      const cs = getComputedStyle(el)
      return {
        what: `${el.tagName.toLowerCase()}.${String(el.className).split(' ')[0]} "${(el.getAttribute('aria-label') || el.textContent || '').trim().slice(0, 30)}"`,
        outline: `${cs.outlineStyle} ${cs.outlineWidth}`,
        focusVisible: el.matches(':focus-visible'),
      }
    })
    if (s) stops.push(s)
    if (stops.length && s && stops.filter((x) => x.what === s.what).length > 1) break
  }
  const chatStops = stops.filter((s) => s)
  // Every chat control reached is drawn with a visible 2 px ring.
  const noRing = chatStops.filter((s) => !s.focusVisible || !/solid 2px/.test(s.outline))
  // Enter on the fold opens it, Space closes it.
  const fold = page.locator('.chat-fold .chat-toggle')
  await fold.focus()
  await page.keyboard.press('Enter')
  const afterEnter = await fold.getAttribute('aria-expanded')
  await page.keyboard.press(' ')
  const afterSpace = await fold.getAttribute('aria-expanded')
  await shot(page, 'keyboard-02-focus')
  record({ check: 'keyboard and focus', viewport: '1280x800', input: 'keyboard only (Tab, Enter, Space)', motion: 'no-preference', observed: { tabStopsInChat: chatStops.map((s) => s.what), withoutVisibleRing: noRing, foldAfterEnter: afterEnter, foldAfterSpace: afterSpace }, files: ['keyboard-02-focus.png'] })
  expect(chatStops.some((s) => s.what.includes('chat-toggle'))).toBe(true)
  expect(chatStops.some((s) => s.what.includes('chat-input'))).toBe(true)
  expect(noRing.filter((s) => !s.what.startsWith('textarea'))).toEqual([])
  expect([afterEnter, afterSpace]).toEqual(['true', 'false'])
})

const seen = new Set()
async function sampleAnimations(page) {
  seen.clear()
  const counts = []
  for (let i = 0; i < 25; i++) {
    const running = await page.evaluate(() =>
      document
        .getAnimations()
        .filter((a) => a.playState === 'running' && a.effect?.target?.closest?.('.chat'))
        .map((a) => `${a.animationName ?? a.constructor.name} on .${String(a.effect.target.className).split(' ').join('.')}`),
    )
    counts.push(running.length)
    if (running.length) seen.add(...running)
    await page.waitForTimeout(120)
  }
  return counts
}

test('reduced motion: nothing in the chat animates while 06 streams', async ({ browser }) => {
  const reduced = await browser.newContext({ viewport: { width: 1280, height: 800 }, reducedMotion: 'reduce' })
  const rp = await reduced.newPage()
  await open(rp, '06-long-stream&chat-realtime=1')
  await expect(rp.locator('.chat-row[data-type="assistant_message"]')).toHaveCount(1)
  const whileReduced = await sampleAnimations(rp)
  const whichReduced = [...seen]
  await reduced.close()

  const normal = await browser.newContext({ viewport: { width: 1280, height: 800 }, reducedMotion: 'no-preference' })
  const np = await normal.newPage()
  await open(np, '06-long-stream&chat-realtime=1')
  await expect(np.locator('.chat-row[data-type="assistant_message"]')).toHaveCount(1)
  const whileNormal = await sampleAnimations(np)
  await normal.close()

  record({ check: 'reduced motion', viewport: '1280x800', input: 'none', motion: 'reduce vs no-preference', observed: { runningAnimationsReduced: whileReduced, whichReduced, runningAnimationsNormal: whileNormal, whichNormal: [...seen] } })
  expect(whichReduced).toEqual([])
  expect(Math.max(...whileReduced)).toBe(0)
  expect(Math.max(...whileNormal)).toBeGreaterThan(0)
})

test('motion recording: 06 streaming at its recorded pace', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, recordVideo: { dir: join(DIR, 'video'), size: { width: 1280, height: 800 } } })
  const page = await ctx.newPage()
  await open(page, '06-long-stream&chat-realtime=1')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished), { timeout: 20_000 }).toBe(true)
  await page.waitForTimeout(1000)
  const video = page.video()
  await ctx.close()
  await video.saveAs(join(DIR, 'motion-06-stream.webm'))
  record({ check: 'motion recording', viewport: '1280x800', input: 'none', motion: 'no-preference', files: ['motion-06-stream.webm'] })
})
