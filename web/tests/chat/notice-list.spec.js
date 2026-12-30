import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true })

test('retained phone chats share one outstanding notice list request', async ({ page }) => {
  const threads = Array.from({ length: 4 }, (_, i) => threadOf({ id: 't_' + i, name: 'Sample ' + i }))
  const hub = await liveHub(page, { threads, linkedTerminal: false })
  let requests = 0
  let finish
  const pending = new Promise((resolve) => { finish = resolve })
  await page.route('**/api/chat/humancheck', async (route) => {
    requests++
    await pending
    await route.fulfill({ json: [] }).catch(() => {}) // identity changes abort older reads
  })
  try {
    await page.goto('/')
    for (let i = 0; i < threads.length; i++) {
      await page.locator('.ph-row').filter({ hasText: 'Sample ' + i }).tap()
      const back = page.getByRole('button', { name: 'Back to chats' })
      await expect(back).toBeVisible()
      await expect(page.locator('.chat-host .chat-timeline')).toHaveCount(i + 1)
      await expect.poll(() => requests).toBe(1)
      if (i < threads.length - 1) await back.tap()
    }
    hub.sendHello({ approval: 'paused' })
    await expect.poll(() => requests).toBe(2)
  } finally {
    finish()
  }
})
