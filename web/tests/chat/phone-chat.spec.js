import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// The phone's chat page (18-mobile 18.4, audit D1): T3's header: Back in a
// glass circle, the title bold on one line, "project · machine" under it,
// no status dot.

const DIR = process.env.EVIDENCE_DIR || 'test-results/phone-chat'
const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: '', machine: 'node:a', cwd: '/home/dev/projects/harbor-api' }), title: 'Rate limit the public search endpoint to sixty requests a minute', machineName: 'devbox', updatedAt: T0 - 60_000 },
]
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Add a rate limit to the public search endpoint. 60 requests per minute per API key.' }, updatedAt: T0 - 90_000 },
  { id: 'a1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'assistant_message', status: 'completed', payload: { text: 'Search has no limit today. I added a sliding window of 60 requests per minute per API key.' }, updatedAt: T0 - 70_000 },
]

for (const vp of [{ width: 390, height: 844 }, { width: 360, height: 780 }]) {
  test.describe(`${vp.width}`, () => {
    test.use({ viewport: vp, hasTouch: true, isMobile: true })
    test(`the chat page's header at ${vp.width}: back circle, one-line title, "project · machine", no status dot`, async ({ page }) => {
      const hub = await liveHub(page, { threads: threads(), linkedTerminal: false })
      hub.items.set('t_a', items)
      hub.runs.set('t_a', [{ id: 'r_1', status: 'completed', startedAt: T0 - 90_000, completedAt: T0 - 70_000 }])
      await page.goto('/')
      await page.locator('.ph-row', { hasText: 'Rate limit' }).tap()
      const head = page.locator('.chat-host[data-chat-tab-id="chat:t_a"] .chat-header')
      await expect(head).toBeVisible()
      await expect(head.locator('.chat-head-sub')).toHaveText('harbor-api · devbox')
      await expect(head.locator('.chat-status')).toBeHidden()
      const back = await head.getByRole('button', { name: 'Back to chats' }).boundingBox()
      expect(Math.round(back.width)).toBe(44)
      expect(Math.round(back.height)).toBe(44)
      const title = head.locator('.chat-title-btn')
      const t = await title.boundingBox()
      expect(t.height).toBeLessThan(23 * 2 + 14 + 1) // one line (plus its touch padding)
      expect(await title.evaluate((e) => getComputedStyle(e).whiteSpace)).toBe('nowrap')
      // Truncated with an ellipsis, inside the header's padding.
      expect(await title.evaluate((e) => e.scrollWidth > e.clientWidth && getComputedStyle(e).textOverflow === 'ellipsis')).toBe(true)
      const h = await head.boundingBox()
      expect(t.x + t.width).toBeLessThanOrEqual(h.x + h.width - 11)
      expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
      await page.screenshot({ path: `${DIR}/chat-${vp.width}.png` })
    })
  })
}
