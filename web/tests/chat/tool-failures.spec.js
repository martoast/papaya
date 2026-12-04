import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// A failed tool reads as one line (the owner saw a raw JSON blob; T3's work
// rows): what was tried, "failed", the reason in words; the raw detail is
// folded under it. Also a failed command and an agent error that carries an
// API's JSON body.

const T0 = Date.now()
const threads = () => [{ ...threadOf({ id: 't_a', name: 'Tools', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 10_000 }]
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Look up the open issues.' }, updatedAt: T0 - 90_000 },
  {
    id: 't1',
    threadId: 't_a',
    runId: 'r_1',
    pos: 2,
    type: 'tool',
    status: 'failed',
    payload: { server: 'tracker', name: 'list_issues', input: { project: 'site', state: 'open' }, output: '{"error":{"code":-32603,"message":"upstream timed out after 30s","data":{"retry":true}}}', failed: true },
    startedAt: T0 - 80_000,
    completedAt: T0 - 79_000,
    updatedAt: T0 - 79_000,
  },
  { id: 'f1', threadId: 't_a', runId: 'r_1', pos: 3, type: 'file_read', status: 'failed', payload: { path: '/home/dev/projects/site/NOTES.md', output: '<tool_use_error>File does not exist.</tool_use_error>' }, startedAt: T0 - 78_000, completedAt: T0 - 77_900, updatedAt: T0 - 77_900 },
  { id: 'c1', threadId: 't_a', runId: 'r_1', pos: 4, type: 'command', status: 'completed', payload: { input: 'npm test', exitCode: 1, output: 'FAIL src/a.test.js\n  ✕ adds (3 ms)' }, startedAt: T0 - 70_000, completedAt: T0 - 60_000, updatedAt: T0 - 60_000 },
  { id: 'e1', threadId: 't_a', runId: 'r_1', pos: 5, type: 'error', status: 'completed', payload: { message: 'API Error: 400 {"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}' }, updatedAt: T0 - 50_000 },
]

for (const [kind, use] of [
  ['desktop', { viewport: { width: 1280, height: 820 } }],
  ['phone', { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true }],
]) {
  test.describe(kind, () => {
    test.use(use)
    test('failed tools, a failed command and an API error read in words on one line; the raw detail is folded', async ({ page }) => {
      const hub = await liveHub(page, { threads: threads() })
      hub.items.set('t_a', items)
      hub.runs.set('t_a', [{ id: 'r_1', status: 'failed', startedAt: T0 - 95_000, completedAt: T0 - 50_000 }])
      await page.goto('/')
      if (kind === 'phone') await page.locator('.ph-row', { hasText: 'Tools' }).tap()
      else await page.locator('#side .nav-card', { hasText: 'Tools' }).click()
      const view = page.locator('.chat-host[data-active="true"]')
      const tool = view.locator('.chat-work', { hasText: 'list_issues' })
      await expect(tool).toBeVisible()
      const line = tool.locator('.chat-work-line')
      await expect(line).toContainText('tracker: list_issues')
      await expect(line).toContainText('failed: Upstream timed out after 30s')
      await expect(line).not.toContainText('{')
      // One line.
      const h = await line.evaluate((e) => e.getBoundingClientRect().height)
      expect(h).toBeLessThan(48)
      await expect(view.locator('.chat-work', { hasText: 'NOTES.md' }).locator('.chat-work-line')).toContainText('failed: File does not exist.')
      await expect(view.locator('.chat-work', { hasText: 'npm test' }).locator('.chat-work-line')).toContainText('failed: exit 1')
      // The error row: the API's message, the JSON folded.
      const err = view.locator('.chat-error')
      await expect(err).toContainText('Prompt is too long: 210000 tokens > 200000 maximum')
      await expect(err).not.toContainText('{"type"')
      await err.getByRole('button', { name: 'Details' }).click()
      await expect(err).toContainText('{"type":"error"')
      // The tool's raw detail when it is opened.
      await line.click()
      await expect(tool).toContainText('"code":-32603')
      await expect(tool).toContainText('"project": "site"')
      await page.screenshot({ path: `test-results/tool-failures/${kind}.png` })
    })
  })
}
