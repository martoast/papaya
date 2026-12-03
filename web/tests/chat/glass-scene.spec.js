import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// A living scene chosen in Appearance shows through the phone's list and
// chat (the owner: "themes do not work in the chat interface").

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Release notes', machine: 'node:a', cwd: '/home/dev/projects/site' }), machineName: 'devbox', updatedAt: T0 - 60_000 },
  { ...threadOf({ id: 't_b', name: '', machine: 'node:a', status: 'running', cwd: '/home/dev/projects/api' }), title: 'Fix the flaky invoice test', machineName: 'devbox', activeRunStartedAt: T0 - 50_000, updatedAt: T0 - 120_000 },
]
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Draft the release notes for 0.5.' }, updatedAt: T0 - 90_000 },
  { id: 'a1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'assistant_message', status: 'completed', payload: { text: 'Here is a first draft: the phone app now follows T3, chats show their status, and terminals keep their place.' }, updatedAt: T0 - 70_000 },
]

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

test('a scene shows through the list and the chat', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads(), linkedTerminal: false, hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
  hub.items.set('t_a', items)
  hub.runs.set('t_a', [{ id: 'r_1', status: 'completed', startedAt: T0 - 90_000, completedAt: T0 - 70_000 }])
  await page.goto('/')
  await page.getByRole('button', { name: 'Settings', exact: true }).tap()
  await page.locator('.ph-setting[data-menu="themes"]').tap()
  const card = page.getByText('Koi Pond').first()
  await card.waitFor({ timeout: 10_000 })
  await card.tap()
  await page.getByRole('button', { name: 'Done', exact: true }).tap()
  await expect.poll(() => page.evaluate(() => document.documentElement.dataset.backdrop ?? null), { timeout: 10_000 }).toBe('on')
  await page.waitForTimeout(2500)
  await page.getByRole('button', { name: 'Chats', exact: true }).tap()
  await page.waitForTimeout(800)
  await page.screenshot({ path: 'test-results/glass/home-390.png' })
  await page.locator('.ph-row', { hasText: 'Release notes' }).tap()
  await page.waitForTimeout(1200)
  await page.screenshot({ path: 'test-results/glass/chat-390.png' })
  // The same scene behind a terminal, for comparison.
  await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap()
  await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
  await page.locator('.ph-new-term').tap()
  await page.selectOption('#modal-host', 'devbox-1')
  await page.locator('[data-act="connect"]').tap()
  await page.locator('.term-host[data-active="true"]').waitFor()
  await page.waitForTimeout(1500)
  await page.screenshot({ path: 'test-results/glass/terminal-390.png' })
  // The dev server keeps the owner's theme: put it back for the specs after this one.
  await page.evaluate(() => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'default' }) }))
})
