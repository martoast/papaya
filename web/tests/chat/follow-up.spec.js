import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

for (const width of [375, 1280]) {
  test.describe('viewport ' + width, () => {
    test.use({ viewport: { width, height: 810 }, hasTouch: width < 600, isMobile: width < 600 })
    test('working chat sends now, later or promotes without stopping at ' + width, async ({ page }) => {
      const t = { ...threadOf({ id: 't_a', name: 'Design', status: 'running' }), activeRunId: 'r1', agent: 'codex' }
      const hub = await liveHub(page, { threads: [t], hello: { ...HELLO, steer: true, queueEdit: true } })
      hub.silentSends.add(t.id)
      hub.runs.set(t.id, ['running', 'queued'].map((status, i) => ({
        threadId: t.id, id: 'r' + (i + 1), userItemId: 'm' + i, status, ordinal: i + 1, origin: 'human',
      })))
      hub.items.set(t.id, ['Make a sketch', 'Later task'].map((text, i) => ({
        id: 'm' + i, threadId: t.id, pos: i + 1, runId: 'r' + (i + 1), type: 'user_message',
        status: i ? 'pending' : 'completed', payload: { text, sender: { kind: 'human' }, intent: i ? 'queued' : 'turn' },
      })))
      await page.goto('/')
      if (width < 600) await page.locator('.ph-row', { hasText: 'Design' }).tap()
      else await page.locator('#side .nav-card', { hasText: 'Design' }).click()
      const input = page.locator('.chat-input')
      await input.fill('Use blue')
      const button = (name) => page.getByRole('button', { name, exact: true })
      await expect(button('Send')).toBeVisible()
      await expect(button('Queue for later')).toBeVisible()
      expect((await input.boundingBox()).width).toBeGreaterThan(60)
      const press = (name) => width < 600 ? button(name).tap() : button(name).click()
      await press('Send')
      await input.fill('Do this later')
      await press('Queue for later')
      await press('Send waiting message now')
      await expect.poll(() => hub.commands.filter((c) => c.type === 'message.send').map((c) => c.mode)).toEqual(['auto', 'queue'])
      await expect.poll(() => hub.commands.some((c) => c.type === 'queue.edit' && c.op === 'promote' && c.runId === 'r2')).toBe(true)
      expect(hub.commands.some((c) => c.type === 'run.interrupt')).toBe(false)
    })
  })
}
