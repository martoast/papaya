import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true })

test('pinch, lift one finger, pan and double tap a shared picture without leaving the chat', async ({ page }) => {
  const hub = await liveHub(page, { threads: [threadOf({ id: 't_a', name: 'Pictures' })], linkedTerminal: false })
  const id = 'med' + '5'.repeat(32)
  hub.items.set('t_a', [{
    id: 'media:' + id, threadId: 't_a', runId: 'r_1', pos: 1, type: 'media', status: 'completed',
    payload: { file: { id, kind: 'image', name: 'proof.png', mime: 'image/png' } }, updatedAt: Date.now(),
  }, {
    id: 'media:second', threadId: 't_a', runId: 'r_1', pos: 2, type: 'media', status: 'completed',
    payload: { file: { id: 'med' + '6'.repeat(32), kind: 'image', name: 'second.png' } }, updatedAt: Date.now(),
  }])
  const png = await page.evaluate(() => {
    const c = document.createElement('canvas')
    c.width = 1200
    c.height = 1800
    const ctx = c.getContext('2d')
    ctx.fillStyle = '#158478'
    ctx.fillRect(0, 0, c.width, c.height)
    ctx.fillStyle = 'white'
    ctx.font = '48px sans-serif'
    ctx.fillText('Sample image', 420, 900)
    return c.toDataURL().split(',')[1]
  })
  await page.route('**/api/media/*', (r) => r.fulfill({ contentType: 'image/png', body: Buffer.from(png, 'base64') }))
  await page.goto('/')
  await page.locator('.ph-row', { hasText: 'Pictures' }).tap()
  const thumb = page.getByRole('button', { name: 'Open proof.png' })
  await thumb.tap()
  const picture = page.locator('.chat-viewer-img')
  await expect(picture).toBeVisible()
  const original = await picture.boundingBox()
  const client = await page.context().newCDPSession(page)
  const send = (type, ...xs) => client.send('Input.dispatchTouchEvent', {
    type, touchPoints: xs.map((x, id) => ({ x, y: 420, id })),
  })
  await send('touchStart', 150, 240)
  await send('touchMove', 110, 280)
  await send('touchMove', 65, 325)
  await expect.poll(async () => (await picture.boundingBox()).width).toBeGreaterThan(original.width * 2.5)
  await send('touchEnd', 65)
  const zoom = await picture.boundingBox()
  await client.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x: 385, y: 420, id: 1 }] })
  await send('touchEnd')
  await expect.poll(async () => (await picture.boundingBox()).x).toBeGreaterThan(zoom.x + 40)
  expect(await page.evaluate(() => visualViewport.scale)).toBe(1)
  await page.touchscreen.tap(180, 420)
  await page.touchscreen.tap(180, 420)
  await expect.poll(async () => (await picture.boundingBox()).width).toBeCloseTo(original.width, 0)
  await expect(page.locator('body')).toHaveAttribute('data-view', 'main')
  await expect(picture).toHaveAttribute('alt', 'proof.png')
  await send('touchStart', 310)
  await send('touchMove', 90)
  await send('touchEnd')
  await expect(picture).toHaveAttribute('alt', 'second.png')
  await send('touchStart', 90)
  await send('touchMove', 310)
  await send('touchEnd')
  await expect(picture).toHaveAttribute('alt', 'proof.png')
  await page.locator('.chat-viewer-close').tap()
  await expect(picture).toHaveCount(0)
  await expect(thumb).toBeVisible()
  await expect(page.locator('body')).toHaveAttribute('data-view', 'main')
})
