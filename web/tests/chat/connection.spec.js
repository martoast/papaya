import { test, expect } from '@playwright/test'
import { resetSessions, newTab, runCommand } from '../helpers.js'

// Package U7: the chat socket cut and restored. One reconnect policy with the
// terminals: probe /healthz before reopening, back off, resume from the
// committed cursor; the header says the state meanwhile, once (14.3).

const open = (page, extra = '') => page.goto(`/?chat-fixture=01-plain-answer&chat-realtime=0${extra}`)
const finished = (page) => expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)
const subscribes = (page) => page.evaluate(() => window.papayaChatMock.received.filter((c) => c.type === 'thread.subscribe'))

test('a dropped socket: the header says Reconnecting…, probed, reopened, resumed from the cursor', async ({ page }) => {
  await open(page)
  await finished(page)
  const before = await subscribes(page)
  const log = []
  page.on('request', (r) => {
    if (new URL(r.url()).pathname === '/healthz') log.push(['probe', Date.now()])
  })
  // The probe answers after 1.5 s: long enough for the state to show (it shows after 400 ms, 14.3).
  await page.route('**/healthz', async (route) => {
    await new Promise((r) => setTimeout(r, 1500))
    await route.fallback()
  })
  await page.evaluate(() => window.papayaChatMock.hubDrop())
  await expect(page.locator('.chat')).toHaveAttribute('data-stale', 'true')
  await expect(page.locator('.chat-stale-mark')).toHaveText('· Reconnecting…')
  // Said once: no line over the timeline, no banner over the composer.
  await expect(page.locator('.chat-transient')).toHaveCount(0)
  await expect(page.locator('.chat-banners')).not.toContainText('Not connected')
  // Back, and resumed with the committed cursor.
  await expect.poll(async () => (await subscribes(page)).length).toBe(before.length + 1)
  const resumed = (await subscribes(page)).at(-1)
  expect(resumed.threadId).toBe('t_demo1')
  expect(resumed.afterSeq).toBe(11)
  expect(log.length).toBeGreaterThan(0)
  await expect(page.locator('.chat')).not.toHaveAttribute('data-stale', 'true')
  await expect(page.locator('.chat-transient')).toHaveCount(0)
  // The transcript stayed on screen throughout.
  await expect(page.locator('.chat-row[data-type="assistant_message"]')).toHaveCount(1)
})

test('while the hub does not answer its probe, nothing reopens; when it does, the chat comes back', async ({ page }) => {
  await open(page)
  await finished(page)
  const before = (await subscribes(page)).length
  await page.route('**/healthz', (route) => route.abort())
  await page.evaluate(() => window.papayaChatMock.hubDrop())
  await expect(page.locator('.chat-stale-mark')).toHaveText('· Offline', { timeout: 10_000 })
  await page.waitForTimeout(2500)
  expect((await subscribes(page)).length).toBe(before)
  await page.unroute('**/healthz')
  // The shared reachability poll (every 4 s) sees it back; the chat reopens at once.
  await expect.poll(async () => (await subscribes(page)).length, { timeout: 15_000 }).toBe(before + 1)
  await expect(page.locator('.chat')).not.toHaveAttribute('data-stale', 'true')
})

test('wake: a socket that looks open but does not answer its ping is replaced', async ({ page }) => {
  await open(page)
  await finished(page)
  const before = (await subscribes(page)).length
  await page.evaluate(() => window.papayaChatMock.mutePings(1))
  // The page's own wake path (main.js) wakes every tab, terminals and chats alike.
  await page.evaluate(() => window.dispatchEvent(new Event('online')))
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.received.filter((c) => c.type === 'ping').length)).toBeGreaterThan(0)
  await expect.poll(async () => (await subscribes(page)).length, { timeout: 10_000 }).toBe(before + 1)
})

test('a streaming overlay does not survive a drop; the reopened stream starts again at rev 1', async ({ page }) => {
  await open(page)
  await finished(page)
  const send = (f) => page.evaluate((x) => window.papayaChatMock.hubSend(x), f)
  await send({ type: 'thread.stream', threadId: 't_demo1', itemId: 'x:live', itemType: 'assistant_message', runId: 'r_9', pos: 9000000, rev: 5, text: 'half an answer' })
  await expect(page.locator('.chat')).toContainText('half an answer')
  const before = (await subscribes(page)).length
  await page.evaluate(() => window.papayaChatMock.hubDrop())
  await expect(page.locator('.chat')).not.toContainText('half an answer')
  await expect.poll(async () => (await subscribes(page)).length).toBe(before + 1)
  await send({ type: 'thread.stream', threadId: 't_demo1', itemId: 'x:live', itemType: 'assistant_message', runId: 'r_9', pos: 9000000, rev: 1, text: 'again from the start' })
  await expect(page.locator('.chat')).toContainText('again from the start')
})

test('terminals and the chat share the wake path; both work after it', async ({ page }) => {
  await resetSessions(page)
  await open(page, '&chat-shell=1')
  await finished(page)
  await newTab(page, { name: 'term' })
  await page.evaluate(() => window.dispatchEvent(new Event('online')))
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.received.filter((c) => c.type === 'ping').length)).toBeGreaterThan(0)
  await runCommand(page, 'echo still-here', 'still-here')
  await page.locator('[data-tab-id="chat-fixture-01-plain-answer"]').click()
  await expect(page.locator('.chat')).not.toHaveAttribute('data-stale', 'true')
})
