import { test, expect } from '@playwright/test'

// The review of 59914f0 (docs/chat/reviews/chat-ui-59914f0.md): touch targets,
// a loading status that moves nothing, anchors through history and resize,
// fades after re-creation, and hostile Markdown making no requests.

const open = (page, q) => page.goto(`/?chat-fixture=${q}${q.includes('realtime') ? '' : '&chat-realtime=0'}`)
const finished = (page) => expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)

// The reading line as the scroller keeps it (scroll.js captureAnchor): the
// first row whose bottom is below the scroll container's top edge, even if
// its top is cut off. Measuring the next row instead made #23 flaky: when the
// top row is a user message cut off at the edge, it is 4 px shorter at the
// narrow width, so the row below it moves by those 4 px while the reading
// line itself holds exactly.
const anchor = (page) =>
  page.evaluate(() => {
    const el = document.querySelector('.chat-scroll')
    const edge = el.getBoundingClientRect().top
    const row = [...el.querySelectorAll('[data-row-key]')].find((r) => r.getBoundingClientRect().bottom > edge)
    return { key: row.dataset.rowKey, top: Math.round(row.getBoundingClientRect().top - edge) }
  })
// The reading line still where it was after the layout has had a few more
// frames (Sol on fix-flakes-993aa3b): the poll takes the first good sample,
// which could come before the correction finished.
async function holds(page, before) {
  for (let i = 0; i < 3; i++) {
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))))
    expect(Math.abs((await offsetOf(page, before.key)) - before.top)).toBeLessThan(3)
  }
}
const offsetOf = (page, key) =>
  page.evaluate((k) => {
    const el = document.querySelector('.chat-scroll')
    const row = el.querySelector(`[data-row-key="${CSS.escape(k)}"]`)
    return Math.round(row.getBoundingClientRect().top - el.getBoundingClientRect().top)
  }, key)

test.describe('touch: narrow viewport, coarse pointer', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  for (const name of ['01-plain-answer', '02-tools-approval', '06-long-stream', '07-more-items', '08-composer']) {
    test(`${name}: every control is at least 44 x 44 CSS px and none overlap`, async ({ page }) => {
      await open(page, name)
      if (name === '02-tools-approval') {
        await expect(page.locator('.chat-status-text')).toHaveText('Needs approval')
        await page.evaluate(() => window.papayaChatMock.send({ type: 'request.respond', requestId: 'q_1', decision: 'allow' }))
      }
      if (name !== '08-composer') await finished(page)
      expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
      // Open everything that opens, so every control exists; lay out every row.
      for (let round = 0; round < 4; round++) {
        const closed = page.locator('.chat [aria-expanded="false"].chat-toggle')
        const n = await closed.count()
        for (let i = n - 1; i >= 0; i--) await closed.nth(i).click()
      }
      await page.addStyleTag({ content: '.chat-row { content-visibility: visible !important; }' })
      const boxes = await page.evaluate(() =>
        [...document.querySelectorAll('.chat button, .chat select, .chat [role="button"]')]
          .filter((el) => !el.disabled && el.getClientRects().length)
          .map((el) => {
            const r = el.getBoundingClientRect()
            // Coordinates inside the element's own scroll region (the timeline
            // scrolls, the header and composer do not): overlap is only
            // possible within one region.
            const region = el.closest('.chat-scroll') ?? el.closest('.chat-composer-area') ?? el.closest('.chat')
            const base = region.getBoundingClientRect()
            return { what: `${el.className} "${el.textContent.trim().slice(0, 24)}"`, region: region.className, x: r.left - base.left, y: r.top - base.top + region.scrollTop, w: r.width, h: r.height }
          }),
      )
      expect(boxes.length).toBeGreaterThan(1)
      const small = boxes.filter((b) => b.w < 43.5 || b.h < 43.5)
      expect(small).toEqual([])
      const overlaps = []
      for (let i = 0; i < boxes.length; i++) {
        for (let j = i + 1; j < boxes.length; j++) {
          const a = boxes[i]
          const b = boxes[j]
          if (a.region !== b.region) continue
          const w = Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x)
          const h = Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y)
          if (w > 0.5 && h > 0.5) overlaps.push(`${a.what} / ${b.what}`)
        }
      }
      expect(overlaps).toEqual([])
      // Nothing scrolls the page sideways.
      expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
    })
  }
})

test('#9: "Loading…" for an omitted body appears without moving the reading line', async ({ page }) => {
  await open(page, 'big-200')
  await expect.poll(() => page.locator('.chat-row').count()).toBeGreaterThan(150)
  await page.evaluate(() => (window.papayaChatDev.itemDelayMs = 2000))
  const scroller = page.locator('.chat-scroll')
  await scroller.evaluate((el) => {
    el.scrollTop = el.scrollHeight / 2
  })
  await page.waitForTimeout(300)
  // Open the first fold in view, its work group, and its command (body omitted).
  const foldKey = await page.evaluate(() => {
    const el = document.querySelector('.chat-scroll')
    const edge = el.getBoundingClientRect().top
    return [...el.querySelectorAll('.chat-fold')].find((r) => r.getBoundingClientRect().top > edge + 40).dataset.rowKey
  })
  await page.locator(`[data-row-key="${foldKey}"] .chat-toggle`).click()
  const group = page.locator(`[data-row-key="${foldKey}"] ~ .chat-group .chat-toggle`).first()
  await group.click()
  const cmd = page.locator('.chat-row[data-type="command"][data-depth="2"] .chat-toggle').first()
  await cmd.click()
  // Before the status shows (under 400 ms), take the reading line below it.
  const below = await page.evaluate(() => {
    const cmd = document.querySelector('.chat-row[data-type="command"][data-depth="2"]')
    let n = cmd.nextElementSibling
    while (n && !n.dataset.rowKey) n = n.nextElementSibling
    return n.dataset.rowKey
  })
  const before = await offsetOf(page, below)
  await expect(page.locator('.chat-loading')).toHaveText('Loading…')
  const during = await offsetOf(page, below)
  expect(during).toBe(before)
  // The body arrives (content, not status): the slot shows it.
  await expect(page.locator('.chat-body-slot[data-phase="ready"]')).toHaveCount(1, { timeout: 4000 })
  test.info().annotations.push({ type: 'measured', description: `reading line before Loading: ${before}px, while shown: ${during}px` })
})

test('#23: loading earlier turns keeps the reading line', async ({ page }) => {
  await open(page, 'big-400&chat-history=40')
  await expect(page.locator('.chat-row')).not.toHaveCount(0)
  const scroller = page.locator('.chat-scroll')
  await scroller.evaluate((el) => {
    el.scrollTop = 0
    el.dispatchEvent(new Event('scroll'))
  })
  await page.waitForTimeout(250)
  const rowsBefore = await page.locator('.chat-row').count()
  const before = await anchor(page)
  await page.getByRole('button', { name: 'Load earlier turns' }).click()
  await expect.poll(() => page.locator('.chat-row').count()).toBeGreaterThan(rowsBefore)
  // Rows inserted above lay out at the next rendering steps (content-visibility),
  // and the anchor is corrected in those same steps: poll until it settles.
  // A broken anchor never settles; a slow browser only takes longer.
  await expect.poll(async () => Math.abs((await offsetOf(page, before.key)) - before.top), { timeout: 2000 }).toBeLessThan(3)
  await holds(page, before)
})

test('#23: a resize keeps the reading line', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await open(page, 'big-400')
  await expect.poll(() => page.locator('.chat-row').count()).toBeGreaterThan(300)
  await page.locator('.chat-scroll').evaluate((el) => {
    el.scrollTop = el.scrollHeight / 2
    el.dispatchEvent(new Event('scroll'))
  })
  await page.waitForTimeout(250)
  const before = await anchor(page)
  await page.setViewportSize({ width: 620, height: 800 })
  // The reflow at the new width and its anchor correction happen over the
  // next rendering steps (as for loaded history above): poll until it
  // settles. A broken anchor never settles; a slow browser takes longer.
  await expect.poll(async () => Math.abs((await offsetOf(page, before.key)) - before.top), { timeout: 2000 }).toBeLessThan(3)
  await holds(page, before)
})

test('#4, #5: a re-created view replays no fade and animates nothing in its first frames', async ({ page }) => {
  await open(page, '06-long-stream&chat-realtime=1')
  await finished(page)
  await page.waitForTimeout(700)
  const result = await page.evaluate(
    () =>
      new Promise((resolve) => {
        window.papayaChatDev.remount()
        const count = () => ({
          rows: document.querySelectorAll('.chat-row-new').length,
          blocks: document.querySelectorAll('.chat-block-new').length,
          running: document.getAnimations().filter((a) => a.effect?.target?.closest?.('.chat-timeline')).length,
        })
        const first = count()
        requestAnimationFrame(() => {
          const second = count()
          requestAnimationFrame(() => resolve({ first, second, third: count() }))
        })
      }),
  )
  expect(result).toEqual({ first: { rows: 0, blocks: 0, running: 0 }, second: { rows: 0, blocks: 0, running: 0 }, third: { rows: 0, blocks: 0, running: 0 } })
})

test('hostile Markdown: no outbound request, no image, only safe links; fenced HTML is text', async ({ page }) => {
  const outbound = []
  page.on('request', (r) => {
    const u = new URL(r.url())
    if (!['127.0.0.1', 'localhost'].includes(u.hostname) && u.protocol !== 'data:') outbound.push(r.url())
  })
  const dialogs = []
  page.on('dialog', async (d) => {
    dialogs.push(d.message())
    await d.dismiss()
  })
  await open(page, '09-hostile-markdown')
  await finished(page)
  const answer = page.locator('.chat-row[data-type="assistant_message"] .chat-md')
  await expect(answer.locator('.chat-code')).toBeVisible()
  // Highlighting ran on the hostile fence, and it is still text.
  await expect.poll(() => answer.locator('.chat-code [class^="hljs-"]').count()).toBeGreaterThan(0)
  await expect(answer.locator('.chat-code')).toContainText('<script src="https://evil.example/steal.js"></script>')
  expect(await page.locator('.chat img, .chat script, .chat iframe').count()).toBe(0)
  // Exactly the safe destinations are links; the others are text.
  expect(await answer.locator('a').evaluateAll((as) => as.map((a) => a.getAttribute('href')))).toEqual([
    'https://tracker.example/pixel.png?u=owner',
    'https://docs.example/guide',
    'mailto:help@example.com',
    // A bare https address in the text is linkified: allowed (http/https), and never fetched.
    'https://evil.example/x.png',
  ])
  // markdown-it refuses javascript:, data: and file: targets itself: the source stays text.
  await expect(answer).toContainText('[run me](javascript:alert(1))')
  await expect(answer).toContainText('[local file](file:///etc/passwd)')
  await expect(answer.locator('.chat-image-link')).toHaveText('Image: tracking pixel')
  await page.waitForTimeout(500)
  expect(outbound).toEqual([])
  expect(dialogs).toEqual([])
})

test('a closed thread drops its transcript and says why; the composer is disabled', async ({ page }) => {
  await open(page, '01-plain-answer')
  await finished(page)
  await expect(page.locator('.chat-row[data-type="assistant_message"]')).toHaveCount(1)
  await page.evaluate(() => window.papayaChatMock.hubSend({ type: 'thread.closed', threadId: 't_demo1', code: 'forbidden' }))
  await expect(page.locator('.chat-closed')).toHaveText('You no longer have access to this thread.')
  await expect(page.locator('.chat-row')).toHaveCount(0)
  expect(await page.locator('.chat').textContent()).not.toContain('To force a deploy')
  await expect(page.locator('.chat-input')).toBeDisabled()
})

test('a socket reopen discards a streaming overlay; a restarted stream at rev 1 shows', async ({ page }) => {
  await open(page, '01-plain-answer')
  await finished(page)
  const send = (frame) => page.evaluate((f) => window.papayaChatMock.hubSend(f), frame)
  const stream = (rev, text) => ({ type: 'thread.stream', threadId: 't_demo1', itemId: 'x:live', itemType: 'assistant_message', runId: 'r_9', pos: 9000000, rev, text })
  await send(stream(7, 'from before the drop'))
  await expect(page.locator('.chat')).toContainText('from before the drop')
  await page.evaluate(() => {
    window.papayaChatMock.close()
    window.papayaChatMock.reopen()
  })
  await expect(page.locator('.chat')).not.toContainText('from before the drop')
  await send(stream(1, 'after the reopen'))
  await expect(page.locator('.chat')).toContainText('after the reopen')
})

test.describe('phone: the terminal keypad', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  test('is hidden under a chat tab and shown again under a terminal', async ({ page }) => {
    const { resetSessions, newTab } = await import('../helpers.js')
    await resetSessions(page)
    await page.goto('/?chat-fixture=01-plain-answer&chat-realtime=0&chat-shell=1')
    await expect(page.locator('[data-tab-id="chat-fixture-01-plain-answer"]')).toBeVisible()
    await expect(page.locator('#keypad')).toBeHidden()
    await newTab(page, { name: 'term' })
    await expect(page.locator('#keypad')).toBeVisible()
    await page.locator('[data-tab-id="chat-fixture-01-plain-answer"]').click()
    await expect(page.locator('#keypad')).toBeHidden()
  })
})

test('phone history loads on upward scroll and leaves the reading line in place', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await open(page, 'big-400&chat-history=12')
  const scroller = page.locator('.chat-scroll')
  await expect(page.getByRole('button', { name: 'Load earlier turns' })).toBeAttached()
  await expect.poll(() => scroller.evaluate((el) => el.scrollTop)).toBeGreaterThan(300)
  const rows = page.locator('.chat-row')
  const count = await rows.count()
  expect(count).toBeLessThan(100)
  await scroller.evaluate((el) => { el.scrollTop = 160 })
  const before = await anchor(page)
  await expect.poll(() => rows.count()).toBeGreaterThan(count)
  await expect.poll(async () => Math.abs((await offsetOf(page, before.key)) - before.top)).toBeLessThan(3)
  await holds(page, before)
})
