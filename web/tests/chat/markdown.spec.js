import { test, expect } from '@playwright/test'

// Package U3: Markdown and code, streaming by blocks, under the page's real
// content security policy (the dev server sends it).

test('06-long-stream: only the last block re-renders while streaming; earlier blocks keep their DOM', async ({ page }) => {
  const errors = []
  page.on('console', (m) => m.type() === 'error' && errors.push(m.text()))
  page.on('pageerror', (e) => errors.push(String(e)))
  await page.goto('/?chat-fixture=06-long-stream')

  // Mark the first block as soon as it exists; it must survive to the end.
  const answer = page.locator('.chat-row[data-type="assistant_message"] .chat-md')
  await expect(answer.locator('.chat-block').first()).toBeAttached()
  await answer.locator('.chat-block').first().evaluate((el) => {
    el.dataset.marked = 'yes'
  })
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished), { timeout: 20_000 }).toBe(true)

  await expect(answer.locator('.chat-block').first()).toHaveAttribute('data-marked', 'yes')
  const blocks = await answer.locator('.chat-block').count()
  expect(blocks).toBeGreaterThanOrEqual(7)

  // Rendering every block on every frame would cost about frames × blocks.
  const streamFrames = 14
  const renders = await page.evaluate(() => window.papayaChatStats.blockRenders)
  console.log('block renders', renders, 'blocks', blocks)
  expect(renders).toBeLessThanOrEqual(streamFrames + blocks + 2)

  // The content: heading (## shown as h4, styled small), list, highlighted code with a title, a table in its own scroller.
  await expect(answer.locator('h4.chat-h2')).toHaveText('Release flow')
  await expect(answer.locator('ol > li')).toHaveCount(4)
  await expect(answer.locator('.chat-code-title')).toHaveText('release.sh')
  await expect.poll(() => answer.locator('.chat-code [class^="hljs-"]').count()).toBeGreaterThan(0)
  await expect(answer.locator('.chat-table-wrap table tr')).toHaveCount(5)
  expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
  expect(errors).toEqual([])
})

test('code blocks: copy shows a check for one second; wrap toggles', async ({ page }) => {
  await page.goto('/?chat-fixture=06-long-stream&chat-realtime=0')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)
  const code = page.locator('.chat-code').first()
  const copy = code.getByRole('button', { name: 'Copy code' })
  await copy.click()
  await expect(code.getByRole('button', { name: 'Copied' })).toHaveText('✓ Copied')
  expect(await page.evaluate(() => navigator.clipboard.readText())).toContain('set -euo pipefail')
  await expect(code.getByRole('button', { name: 'Copy code' })).toHaveText('Copy', { timeout: 2000 })
  const wrap = code.getByRole('button', { name: 'Wrap' })
  await wrap.click()
  await expect(wrap).toHaveAttribute('aria-pressed', 'true')
  await expect(code.locator('pre')).toHaveClass(/chat-code-wrap/)
})

test('a file path in inline code is a chip that asks the page to open it', async ({ page }) => {
  await page.goto('/?chat-fixture=01-plain-answer&chat-realtime=0')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)
  await page.evaluate(() => {
    window.openedFiles = []
    document.addEventListener('papaya:open-file', (e) => window.openedFiles.push(e.detail))
  })
  await page.locator('.chat-path', { hasText: 'deploy/deploy.sh:41' }).click()
  expect(await page.evaluate(() => window.openedFiles)).toEqual([{ path: 'deploy/deploy.sh', line: 41, endLine: null }])
})

test('links from the model: external ones open in a new tab without opener; nothing else is a link', async ({ page }) => {
  await page.goto('/?chat-fixture=05-attachments-xss-agent-message&chat-realtime=0')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock?.finished)).toBe(true)
  const links = await page.locator('.chat-md a').evaluateAll((as) => as.map((a) => [a.protocol, a.target, a.rel]))
  for (const [protocol, target, rel] of links) {
    expect(['http:', 'https:', 'mailto:']).toContain(protocol)
    if (protocol !== 'mailto:') {
      expect(target).toBe('_blank')
      expect(rel).toBe('noopener noreferrer')
    }
  }
  // No image from the model's text: the only one is the message's attachment, served by the hub.
  expect(await page.locator('.chat img:not(.chat-attach-image img)').count()).toBe(0)
})
