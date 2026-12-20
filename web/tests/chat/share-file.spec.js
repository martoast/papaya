import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// A document an agent fetched for the person (share_file; Alex, 2026-12-19:
// "get me that PDF") arrives as a download card: its name, type and size,
// a link to the hub's media that downloads it; desktop and phone.
const T0 = Date.now()
const id = 'med' + '5'.repeat(32)
const fileItem = {
  id: 'media:' + id, threadId: 't_a', runId: 'r_1', pos: 2, type: 'media', status: 'completed',
  payload: { file: { id, kind: 'file', name: 'factura-diciembre.pdf', mime: 'application/pdf', size: 245760 }, caption: 'The December invoice' },
  startedAt: T0 - 5000, completedAt: T0 - 4000, updatedAt: T0 - 4000,
}

for (const vp of [
  { name: 'desktop', size: { width: 1280, height: 820 } },
  { name: 'phone', size: { width: 390, height: 844 } },
]) {
  test(`${vp.name}: a shared PDF is a download card in the chat`, async ({ page }) => {
    await page.setViewportSize(vp.size)
    const hub = await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Errands', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 }], linkedTerminal: false })
    hub.items.set('t_a', [{ id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Get me the invoice PDF.' }, updatedAt: T0 - 6000 }, fileItem])
    await page.goto('/')
    await page.locator(vp.name === 'phone' ? '.ph-row' : '#side .nav-card', { hasText: 'Errands' }).click()
    const card = page.locator('.chat-host[data-active="true"] .chat-row[data-type="media"] a.chat-media-file')
    await expect(card).toHaveAttribute('href', '/api/media/' + id)
    await expect(card).toHaveAttribute('download', 'factura-diciembre.pdf')
    await expect(card.locator('.chat-media-file-name')).toHaveText('factura-diciembre.pdf')
    await expect(card.locator('.chat-media-file-meta')).toHaveText('PDF · 240 KB · tap to download')
    const box = await card.boundingBox()
    expect(box.x + box.width).toBeLessThanOrEqual(vp.size.width)
  })
}
