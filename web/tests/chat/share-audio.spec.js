import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// An audio file an agent shared (papaya-share, share_file: a voice note, a
// sample to pick from; Alex, 2026-12-13) plays in the chat: the browser's
// player, its name, the caption; desktop and phone.
const T0 = Date.now()
const audioItem = {
  id: 'media:med' + '4'.repeat(32), threadId: 't_a', runId: 'r_1', pos: 2, type: 'media', status: 'completed',
  payload: { file: { id: 'med' + '4'.repeat(32), kind: 'audio', name: 'voz-ash.ogg', mime: 'audio/ogg', size: 24000 }, caption: 'Voice "ash", Spanish sample' },
  startedAt: T0 - 5000, completedAt: T0 - 4000, updatedAt: T0 - 4000,
}

for (const vp of [
  { name: 'desktop', size: { width: 1280, height: 820 } },
  { name: 'phone', size: { width: 390, height: 844 } },
]) {
  test(`${vp.name}: a shared audio file plays in the chat`, async ({ page }) => {
    await page.setViewportSize(vp.size)
    const hub = await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Colibri', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 }], linkedTerminal: false })
    hub.items.set('t_a', [{ id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Send me the voices.' }, updatedAt: T0 - 6000 }, audioItem])
    await page.goto('/')
    await page.locator(vp.name === 'phone' ? '.ph-row' : '#side .nav-card', { hasText: 'Colibri' }).click()
    const media = page.locator('.chat-host[data-active="true"] .chat-row[data-type="media"]')
    const audio = media.locator('audio')
    await expect(audio).toHaveAttribute('src', '/api/media/med' + '4'.repeat(32))
    await expect(audio).toHaveAttribute('controls')
    await expect(audio).toHaveAttribute('preload', 'metadata')
    await expect(media.locator('.chat-media-audio-name')).toHaveText('voz-ash.ogg')
    await expect(media.locator('figcaption')).toHaveText('Voice "ash", Spanish sample')
    const box = await audio.boundingBox()
    expect(box.width).toBeGreaterThan(200)
    expect(box.x + box.width).toBeLessThanOrEqual(vp.size.width)
  })
}
