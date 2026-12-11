import { test, expect } from '@playwright/test'

// Package U2: the timeline against the fixtures and a synthetic long thread
// (?chat-fixture=big-2000). Numbers checked here come from
// docs/chat/14-interface-feel.md as amended by 12 (Part 5).

const open = (page, name, realtime = false) => page.goto(`/?chat-fixture=${name}${realtime ? '' : '&chat-realtime=0'}`)
const finished = (page) => expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)

// Opens every fold, group and subagent until nothing closed is left.
async function openAll(page) {
  for (let round = 0; round < 6; round++) {
    const closed = page.locator('.chat [aria-expanded="false"].chat-toggle')
    const n = await closed.count()
    if (!n) return
    for (let i = n - 1; i >= 0; i--) await closed.nth(i).click()
  }
}

test('every v1 item type renders as a row', async ({ page }) => {
  const seen = new Set()
  for (const name of ['01-plain-answer', '02-tools-approval', '03-question-plan', '04-error-queue-steer-limit', '05-attachments-xss-agent-message', '06-long-stream', '07-more-items']) {
    await open(page, name)
    if (name === '02-tools-approval') {
      await expect(page.locator('.chat-status-text')).toHaveText('Needs approval')
      await page.evaluate(() => window.papayaChatMock.send({ type: 'request.respond', requestId: 'q_1', decision: 'allow' }))
    }
    if (name === '03-question-plan') {
      // Answer the question so the fixture plays on to the plan.
      await expect(page.locator('.chat-status-text')).toHaveText('Needs an answer')
      const waiting = await page.evaluate(() => window.papayaChatMock.waitingFor)
      if (waiting) {
        const { clientId, ...command } = waiting
        await page.evaluate((c) => window.papayaChatMock.send(c), command)
      }
    }
    await page.waitForTimeout(300)
    await openAll(page)
    for (const t of await page.locator('.chat-row[data-type]').evaluateAll((els) => els.map((e) => e.dataset.type))) seen.add(t)
    expect(await page.evaluate(() => window.papayaChatMock.mismatches.length)).toBe(0)
  }
  const want = ['user_message', 'assistant_message', 'reasoning', 'command', 'file_change', 'file_read', 'search', 'web', 'tool', 'todo_list', 'plan', 'approval', 'question', 'subagent', 'notice', 'error', 'compaction', 'checkpoint', 'interrupt']
  expect(want.filter((t) => !seen.has(t))).toEqual([])
})

test('a finished turn folds under "Worked for"; the answer stays; the fold opens and closes', async ({ page }) => {
  await open(page, '02-tools-approval')
  await expect(page.locator('.chat-status-text')).toHaveText('Needs approval')
  await page.evaluate(() => window.papayaChatMock.send({ type: 'request.respond', requestId: 'q_1', decision: 'allow' }))
  await finished(page)

  const fold = page.locator('.chat-fold .chat-toggle')
  await expect(fold).toHaveCount(1)
  await expect(fold).toContainText(/^›?Worked for \d/)
  await expect(fold).toHaveAttribute('aria-expanded', 'false')
  // The final answer, the todo list and the checkpoint stay visible.
  await expect(page.locator('.chat-row[data-type="todo_list"]')).toHaveCount(1)
  await expect(page.locator('.chat-row[data-type="checkpoint"]')).toHaveCount(1)
  await expect(page.locator('.chat-row[data-type="command"]')).toHaveCount(0)

  await fold.click()
  await expect(fold).toHaveAttribute('aria-expanded', 'true')
  await expect(page.locator('.chat-row[data-depth="1"]').first()).toBeVisible()
  await fold.click()
  await expect(page.locator('.chat-row[data-depth="1"]')).toHaveCount(0)
})

test('a subagent nests its own work and opens to it', async ({ page }) => {
  await open(page, '07-more-items')
  await finished(page)
  await page.locator('.chat-fold .chat-toggle').click()
  const sub = page.locator('.chat-row[data-type="subagent"] .chat-toggle')
  await expect(sub).toContainText('Explore')
  await sub.click()
  await expect(page.locator('.chat-row[data-depth="2"]').first()).toBeVisible()
  // The agent sender line and the warning notice are never folded.
  await expect(page.locator('.chat-row[data-sender="agent"]')).toHaveCount(1)
  await expect(page.locator('.chat-notice-warn')).toHaveCount(1)
})

test('rows present at the first paint do not animate', async ({ page }) => {
  await open(page, 'big-400')
  await expect(page.locator('.chat-row').first()).toBeAttached()
  await page.waitForTimeout(100)
  expect(await page.locator('.chat-row-new').count()).toBe(0)
})

test('a 2,000-row thread opens at the end and scrolls smoothly', async ({ page }) => {
  await open(page, 'big-2000')
  const scroller = page.locator('.chat-scroll')
  await expect.poll(() => page.locator('.chat-row').count(), { timeout: 20_000 }).toBeGreaterThan(1900)
  // Opens following: at the end.
  await expect.poll(() => scroller.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThan(2)

  // Scroll up in wheel steps, measuring frame gaps: up to 400 steps of
  // 600 px (240,000 px through the long thread) or 10 s, whichever comes
  // first. The smoothness measured is the same; scrolling all the way to the
  // top (rows above laying out at their real size as it goes) could take
  // most of the test's budget on a slow machine.
  const frames = await page.evaluate(async () => {
    const el = document.querySelector('.chat-scroll')
    const gaps = []
    const start = performance.now()
    let last = start
    let steps = 0
    await new Promise((resolve) => {
      const step = (now) => {
        gaps.push(now - last)
        last = now
        el.scrollTop = Math.max(0, el.scrollTop - 600)
        if (el.scrollTop > 0 && ++steps < 400 && now - start < 10_000) requestAnimationFrame(step)
        else resolve()
      }
      requestAnimationFrame(step)
    })
    gaps.sort((a, b) => a - b)
    return { count: gaps.length, p95: gaps[Math.floor(gaps.length * 0.95)], max: gaps[gaps.length - 1] }
  })
  console.log('scroll frames', JSON.stringify(frames))
  expect(frames.count).toBeGreaterThan(20)
  expect(frames.p95).toBeLessThan(50)
})

test('the jump button: appears 150 ms after leaving the end, names it, returns there, takes no focus', async ({ page }) => {
  await open(page, 'big-400')
  const scroller = page.locator('.chat-scroll')
  await expect.poll(() => page.locator('.chat-row').count()).toBeGreaterThan(300)
  await scroller.evaluate((el) => {
    el.scrollTop = el.scrollHeight / 2
  })
  const jump = page.locator('.chat-jump')
  // Not at once...
  expect(await jump.count()).toBe(0)
  // ...but shortly after.
  await expect(jump).toHaveText('Scroll to end')
  await page.locator('.chat-scroll').focus()
  await jump.click()
  await expect(jump).toHaveCount(0)
  await expect.poll(() => scroller.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThan(2)
  expect(await page.evaluate(() => document.activeElement?.className)).not.toContain('chat-jump')
})

test('while scrolled away, the line being read stays put when a fold above it opens', async ({ page }) => {
  await open(page, 'big-400')
  const scroller = page.locator('.chat-scroll')
  await expect.poll(() => page.locator('.chat-row').count()).toBeGreaterThan(300)
  await scroller.evaluate((el) => {
    el.scrollTop = el.scrollHeight / 2
    el.dispatchEvent(new Event('scroll'))
  })
  await page.waitForTimeout(200)
  const before = await page.evaluate(() => {
    const el = document.querySelector('.chat-scroll')
    const edge = el.getBoundingClientRect().top
    const row = [...el.querySelectorAll('[data-row-key]')].find((r) => r.getBoundingClientRect().bottom > edge + 40)
    return { key: row.dataset.rowKey, top: row.getBoundingClientRect().top - edge }
  })
  // Open a fold well above the reading line.
  await page.evaluate(() => {
    const el = document.querySelector('.chat-scroll')
    const edge = el.getBoundingClientRect().top
    const folds = [...el.querySelectorAll('.chat-fold .chat-toggle')].filter((b) => b.getBoundingClientRect().bottom < edge - 200)
    folds[folds.length - 1].click()
  })
  await page.waitForTimeout(200)
  const after = await page.evaluate((key) => {
    const el = document.querySelector('.chat-scroll')
    const row = el.querySelector(`[data-row-key="${key}"]`)
    return row.getBoundingClientRect().top - el.getBoundingClientRect().top
  }, before.key)
  expect(Math.abs(after - before.top)).toBeLessThan(3)
})

test('a long user message folds at 11 rem with "Show full message"; a short one does not fold', async ({ page }) => {
  await open(page, '06-long-stream')
  await finished(page)
  const bubble = page.locator('.chat-row[data-type="user_message"] .chat-bubble')
  await expect(bubble).toHaveAttribute('data-folded', 'true')
  const px = await page.evaluate(() => parseFloat(getComputedStyle(document.documentElement).fontSize))
  const h = await bubble.locator('.chat-bubble-body').evaluate((el) => el.getBoundingClientRect().height)
  expect(Math.abs(h - 11 * px)).toBeLessThan(2)
  const more = bubble.getByRole('button', { name: 'Show full message' })
  await more.click()
  await expect(bubble).not.toHaveAttribute('data-folded', 'true')
  await expect(bubble).toContainText('FAILED: registry refused the push')
  await bubble.getByRole('button', { name: 'Show less' }).click()
  await expect(bubble).toHaveAttribute('data-folded', 'true')

  await open(page, '01-plain-answer')
  await finished(page)
  await expect(page.locator('.chat-row[data-type="user_message"] .chat-bubble')).not.toHaveAttribute('data-folded', 'true')
  await expect(page.getByRole('button', { name: 'Show full message' })).toHaveCount(0)
})
