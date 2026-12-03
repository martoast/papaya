import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

// Attachments as T3's (release-0.4): a file uploads the moment it is picked,
// pasted or dropped, with its own progress; a failed one shows why and can be
// retried or removed; a send waits for running uploads and is blocked only by
// a failed one; message.send names the hub's ids; the sent message shows its
// images as thumbnails (tap: full screen) and its files as chips. The
// composer switches attachments on when the hello says attachments: true.

const ON = { ...HELLO, attachments: true }
const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==', 'base64')
const png = (name) => ({ name, mimeType: 'image/png', buffer: PNG })
const txt = (name, body = 'hello notes\n') => ({ name, mimeType: 'text/plain', buffer: Buffer.from(body) })
const threads = () => [{ ...threadOf({ id: 't_a', name: 'Deploy', machine: 'node:a', cwd: '/home/dev/projects/site' }), machineName: 'devbox' }]
const view = (page) => page.locator('.chat-host[data-active="true"]')
const sends = (hub) => hub.commands.filter((c) => c.type === 'message.send')

async function desktop(page, opts = {}) {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const hub = await liveHub(page, { threads: threads(), hello: ON, ...opts })
  await page.goto('/')
  await page.locator('#side .nav-card', { hasText: 'Deploy' }).click()
  await expect(view(page).locator('[data-composer]')).toBeVisible()
  return hub
}

test.describe('desktop', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('pick an image and a file: each uploads at once, the send names their ids, the message shows a thumbnail (full screen on tap) and a chip', async ({ page }) => {
    const hub = await desktop(page)
    const attach = view(page).locator('.chat-comp-attach')
    await expect(attach).not.toHaveAttribute('data-off', 'true')
    const chooser = page.waitForEvent('filechooser')
    await attach.click()
    await (await chooser).setFiles([png('shot.png'), txt('notes.txt')])
    const tiles = view(page).locator('.chat-attach-tile')
    await expect(tiles).toHaveCount(2)
    await expect(tiles.nth(0)).toHaveAttribute('data-status', 'ready')
    await expect(tiles.nth(1)).toHaveAttribute('data-status', 'ready')
    // Both at once (they finish in either order); the send keeps the order they were picked in.
    const id = (name) => hub.uploads.find((u) => u.name === name)?.id
    expect(hub.uploads.find((u) => u.name === 'shot.png').kind).toBe('image')
    expect(hub.uploads.find((u) => u.name === 'notes.txt').kind).toBe('file')
    await view(page).locator('.chat-input').fill('Look at these')
    await view(page).locator('.chat-input').press('Enter')
    await expect.poll(() => sends(hub).length).toBe(1)
    expect(sends(hub)[0].attachments).toEqual([id('shot.png'), id('notes.txt')])
    await expect(tiles).toHaveCount(0)
    // The sent message: the image as a loaded thumbnail, the file as a link.
    const thumb = view(page).locator('.chat-attach-image img')
    await expect(thumb).toBeVisible()
    await expect.poll(() => thumb.evaluate((i) => i.complete && i.naturalWidth)).toBe(1)
    await expect(view(page).locator('.chat-attachments a', { hasText: 'notes.txt' })).toHaveAttribute('href', `/api/attachments/${id('notes.txt')}`)
    await view(page).locator('.chat-attach-image').click()
    const viewer = page.getByRole('dialog', { name: 'shot.png' })
    await expect(viewer).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(viewer).toHaveCount(0)
  })

  test('a refused upload says why, blocks the send until retried or removed; a dropped connection retries', async ({ page }) => {
    const hub = await desktop(page, { uploadRefuse: { 'bad.png': 'bad_image', 'flaky.txt': 'network' } })
    await view(page).locator('input[type=file]').setInputFiles([png('bad.png'), txt('flaky.txt')])
    const bad = view(page).locator('.chat-attach-tile', { hasText: 'bad.png' })
    const flaky = view(page).locator('.chat-attach-tile', { hasText: 'flaky.txt' })
    await expect(bad).toHaveAttribute('data-status', 'failed')
    await expect(flaky).toHaveAttribute('data-status', 'failed')
    await expect(bad.getByRole('button', { name: /Retry bad\.png: The image cannot be read/ })).toBeVisible()
    await expect(flaky.getByRole('button', { name: /could not be reached/ })).toBeVisible()
    await view(page).locator('.chat-input').fill('with files')
    await view(page).locator('.chat-input').press('Enter')
    await expect(view(page).getByRole('alert')).toContainText('Retry or remove the attachment that failed.')
    expect(sends(hub)).toHaveLength(0)
    // The connection is back: retry the flaky one; remove the bad one.
    hub.uploadRefuse = {}
    await flaky.getByRole('button', { name: /Retry/ }).click()
    await expect(flaky).toHaveAttribute('data-status', 'ready')
    await bad.getByRole('button', { name: 'Remove bad.png' }).click()
    await expect(view(page).locator('.chat-attach-tile')).toHaveCount(1)
    await view(page).locator('.chat-input').press('Enter')
    await expect.poll(() => sends(hub).length).toBe(1)
    expect(sends(hub)[0].attachments).toEqual(['att_1'])
  })

  test('a send while uploads run waits for them, then goes with their ids', async ({ page }) => {
    const hub = await desktop(page, { uploadDelay: 1500 })
    await view(page).locator('input[type=file]').setInputFiles([txt('a.txt'), txt('b.txt')])
    await expect(view(page).locator('.chat-attach-tile[data-status="uploading"]')).toHaveCount(2)
    await view(page).locator('.chat-input').fill('when ready')
    await view(page).locator('.chat-input').press('Enter')
    await expect(view(page).locator('.chat-attach-waiting')).toBeVisible()
    expect(sends(hub)).toHaveLength(0)
    await expect.poll(() => sends(hub).length, { timeout: 8000 }).toBe(1)
    const id = (name) => hub.uploads.find((u) => u.name === name)?.id
    expect(sends(hub)[0].attachments).toEqual([id('a.txt'), id('b.txt')])
    expect(sends(hub)[0].text).toBe('when ready')
    await expect(view(page).locator('.chat-attach-waiting')).toHaveCount(0)
  })

  test('paste and drop add files; a large image is fitted (JPEG, at most 2048 px) before it uploads', async ({ page }) => {
    const hub = await desktop(page)
    // Paste an image into the field.
    await view(page)
      .locator('.chat-input')
      .evaluate((el, b64) => {
        const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0))
        const dt = new DataTransfer()
        dt.items.add(new File([bytes], 'pasted.png', { type: 'image/png' }))
        el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }))
      }, PNG.toString('base64'))
    await expect(view(page).locator('.chat-attach-tile', { hasText: 'pasted.png' })).toHaveAttribute('data-status', 'ready')
    // Drop a big picture on the chat.
    await view(page)
      .locator('.chat')
      .evaluate(async (el) => {
        const c = new OffscreenCanvas(3200, 1800)
        const g = c.getContext('2d')
        const grad = g.createLinearGradient(0, 0, 3200, 1800)
        grad.addColorStop(0, '#f80')
        grad.addColorStop(1, '#08f')
        g.fillStyle = grad
        g.fillRect(0, 0, 3200, 1800)
        const blob = await c.convertToBlob({ type: 'image/png' })
        const dt = new DataTransfer()
        dt.items.add(new File([blob], 'big.png', { type: 'image/png' }))
        el.dispatchEvent(new DragEvent('dragover', { dataTransfer: dt, bubbles: true, cancelable: true }))
        el.dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }))
      })
    await expect(view(page).locator('.chat-attach-tile')).toHaveCount(2)
    await expect(view(page).locator('.chat-attach-tile').nth(1)).toHaveAttribute('data-status', 'ready', { timeout: 10_000 })
    const big = hub.uploads.find((u) => u.name.startsWith('big'))
    expect(big.name).toBe('big.jpg')
    expect(big.mime).toBe('image/jpeg')
    expect(big.size).toBeLessThanOrEqual(3_500_000)
    const dims = await page.evaluate(async (id) => {
      const b = await createImageBitmap(await (await fetch(`/api/attachments/${id}`)).blob())
      return [b.width, b.height]
    }, big.id)
    expect(Math.max(...dims)).toBe(2048)
    expect(dims[1]).toBe(1152)
  })

  test('off until the hello says attachments: then the + opens the picker', async ({ page }) => {
    const hub = await desktop(page, { hello: { ...HELLO, attachments: false } })
    const attach = view(page).locator('.chat-comp-attach')
    await expect(attach).toHaveAttribute('data-off', 'true')
    await attach.click()
    await expect(view(page).getByRole('alert')).toContainText('not switched on yet')
    hub.sendHello({ attachments: true })
    await expect(attach).not.toHaveAttribute('data-off', 'true')
    const chooser = page.waitForEvent('filechooser', { timeout: 3000 })
    await attach.click()
    await chooser
  })
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 800 }, hasTouch: true, isMobile: true })

  test('the + opens the picker; the strip sits above the field in the pill, tiles 72 px, nothing scrolls sideways', async ({ page }) => {
    await page.goto('/healthz')
    await page.evaluate(() => localStorage.clear())
    const hub = await liveHub(page, { threads: threads(), hello: ON })
    await page.goto('/')
    await page.locator('.ph-row', { hasText: 'Deploy' }).tap()
    await expect(view(page).locator('[data-composer]')).toBeVisible()
    const chooser = page.waitForEvent('filechooser')
    await view(page).locator('.chat-comp-attach').tap()
    await (await chooser).setFiles([png('one.png'), txt('two.txt'), png('three.png')])
    await expect(view(page).locator('.chat-attach-tile[data-status="ready"]')).toHaveCount(3)
    const m = await page.evaluate(() => {
      const r = (s) => document.querySelector(`.chat-host[data-active="true"] ${s}`).getBoundingClientRect()
      const strip = r('.chat-attach-strip')
      const input = r('.chat-input')
      const form = r('.chat-composer')
      const tile = r('.chat-attach-tile')
      return { strip, input, form, tile, hScroll: document.scrollingElement.scrollWidth > document.scrollingElement.clientWidth }
    })
    expect(m.strip.bottom).toBeLessThanOrEqual(m.input.top + 1)
    expect(m.strip.top).toBeGreaterThanOrEqual(m.form.top - 1)
    expect(Math.round(m.tile.width)).toBe(72)
    expect(m.hScroll).toBe(false)
    await view(page).locator('.chat-attach-tile', { hasText: 'two.txt' }).getByRole('button', { name: 'Remove two.txt' }).tap()
    await expect(view(page).locator('.chat-attach-tile')).toHaveCount(2)
    // Files alone can be sent.
    await view(page).locator('.chat-send-circle').tap()
    await expect.poll(() => sends(hub).length).toBe(1)
    const id = (name) => hub.uploads.find((u) => u.name === name)?.id
    expect(sends(hub)[0].attachments).toEqual([id('one.png'), id('three.png')])
    await expect(view(page).locator('.chat-attach-image')).toHaveCount(2)
  })
})
