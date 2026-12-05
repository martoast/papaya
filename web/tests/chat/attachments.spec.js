import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO, ATTACH_LIMITS } from './live-hub.js'

// Attachments as T3's, to the hub's contract (chat-attach): an image uploads
// the moment it is picked, pasted or dropped, with its own progress; a
// refused one says why (retry only where trying again can work: not reached,
// busy); a send waits for running uploads and is blocked by a failed one;
// message.send names the hub's ids. Images only in this release
// (limits.files false): the picker offers images, a file gets a tile that says
// it is not supported and never uploads. Nothing is made WebP: transparency
// goes up as PNG, the rest JPEG. Thumbnails are fetched once per id (the hub
// answers no-store) and tap to full screen. It switches on with the hello.

const ON = { ...HELLO, attachments: true, limits: ATTACH_LIMITS }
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

  test('pick an image and a file: the image uploads at once, the file says it is not supported and blocks the send until removed; the message shows the thumbnail (fetched once, full screen on tap)', async ({ page }) => {
    const hub = await desktop(page)
    const attach = view(page).locator('.chat-comp-attach')
    await expect(attach).not.toHaveAttribute('data-off', 'true')
    // The picker offers images (and the ones converted here) only.
    const accept = await view(page).locator('input[type=file]').getAttribute('accept')
    expect(accept.split(',')).toEqual(expect.arrayContaining(['image/png', 'image/jpeg', 'image/gif', 'image/heic', '.heic']))
    expect(accept).not.toContain('*')
    const chooser = page.waitForEvent('filechooser')
    await attach.click()
    await (await chooser).setFiles([png('shot.png'), txt('notes.txt')])
    const shot = view(page).locator('.chat-attach-tile', { hasText: 'shot.png' })
    const notes = view(page).locator('.chat-attach-tile', { hasText: 'notes.txt' })
    // Both notices at once: the file's and (below) nothing replaces it.
    await expect(shot).toHaveAttribute('data-status', 'ready')
    await expect(notes).toHaveAttribute('data-status', 'failed')
    await expect(notes).toContainText('Not supported yet')
    await expect(notes.getByRole('button', { name: /Retry/ })).toHaveCount(0)
    await expect(view(page).getByRole('alert')).toContainText('Files are not supported yet')
    expect(hub.uploads.map((u) => u.name)).toEqual(['shot.png']) // the file never went up
    await view(page).locator('.chat-input').fill('Look at this')
    await view(page).locator('.chat-input').press('Enter')
    await expect(view(page).getByRole('alert')).toContainText('Retry or remove the attachment that failed.')
    expect(sends(hub)).toHaveLength(0)
    await notes.getByRole('button', { name: 'Remove notes.txt' }).click()
    await view(page).locator('.chat-input').press('Enter')
    await expect.poll(() => sends(hub).length).toBe(1)
    expect(sends(hub)[0].attachments).toEqual(['att_1'])
    await expect(view(page).locator('.chat-attach-tile')).toHaveCount(0)
    // The sent message: the image as a loaded thumbnail from an object URL.
    const thumb = view(page).locator('.chat-attach-image img')
    await expect(thumb).toBeVisible()
    await expect.poll(() => thumb.evaluate((i) => i.complete && i.naturalWidth)).toBe(1)
    expect(await thumb.getAttribute('src')).toMatch(/^blob:/)
    await view(page).locator('.chat-attach-image').click()
    const viewer = page.getByRole('dialog', { name: 'shot.png' })
    await expect(viewer.locator('img')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(viewer).toHaveCount(0)
    // Fetched once for the page's life (no-store on the hub), not per render.
    expect(hub.downloads).toBe(1)
    await expect(view(page).locator('.chat-attachments a')).toHaveCount(0) // no file links while files are off
  })

  test('a refused upload says why and blocks the send until removed; one that could not reach Papaya retries', async ({ page }) => {
    const hub = await desktop(page, { uploadRefuse: { 'bad.png': 'bad_image', 'flaky.png': 'network' } })
    await view(page).locator('input[type=file]').setInputFiles([png('bad.png'), png('flaky.png')])
    const bad = view(page).locator('.chat-attach-tile', { hasText: 'bad.png' })
    const flaky = view(page).locator('.chat-attach-tile', { hasText: 'flaky.png' })
    await expect(bad).toHaveAttribute('data-status', 'failed')
    await expect(flaky).toHaveAttribute('data-status', 'failed')
    // A refusal that trying again cannot change: its reason, no retry.
    await expect(bad.getByRole('note', { name: 'bad.png: The image cannot be read.' })).toBeVisible()
    await expect(bad.getByRole('button', { name: /Retry/ })).toHaveCount(0)
    // The reasons in words a finger can read, under the box.
    await expect(view(page).getByRole('alert')).toContainText('bad.png: The image cannot be read.')
    await expect(view(page).getByRole('alert')).toContainText('flaky.png: Papaya could not be reached')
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
    await view(page).locator('input[type=file]').setInputFiles([png('a.png'), png('b.png')])
    await expect(view(page).locator('.chat-attach-tile[data-status="uploading"]')).toHaveCount(2)
    await view(page).locator('.chat-input').fill('when ready')
    await view(page).locator('.chat-input').press('Enter')
    await expect(view(page).locator('.chat-attach-waiting')).toBeVisible()
    expect(sends(hub)).toHaveLength(0)
    await expect.poll(() => sends(hub).length, { timeout: 8000 }).toBe(1)
    const id = (name) => hub.uploads.find((u) => u.name === name)?.id
    expect(sends(hub)[0].attachments).toEqual([id('a.png'), id('b.png')])
    expect(sends(hub)[0].text).toBe('when ready')
    await expect(view(page).locator('.chat-attach-waiting')).toHaveCount(0)
  })

  test('paste and drop add images; a large one is fitted (JPEG, at most 2048 px), one with transparency stays PNG, WebP is converted, nothing goes up as WebP', async ({ page }) => {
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
    // A big picture with see-through pixels goes up as PNG; a WebP as JPEG.
    await view(page)
      .locator('.chat')
      .evaluate(async (el) => {
        const make = async (w, h, type, clear) => {
          const c = new OffscreenCanvas(w, h)
          const g = c.getContext('2d')
          g.fillStyle = '#3a6'
          g.fillRect(0, 0, w, h)
          if (clear) g.clearRect(0, 0, w / 2, h / 2)
          return c.convertToBlob({ type })
        }
        const dt = new DataTransfer()
        dt.items.add(new File([await make(2600, 1300, 'image/png', true)], 'logo.png', { type: 'image/png' }))
        dt.items.add(new File([await make(400, 300, 'image/webp', false)], 'small.webp', { type: 'image/webp' }))
        // A GIF (the hub refuses GIF): its first frame goes up, still.
        const gif = Uint8Array.from(atob('R0lGODlhAQABAIAAAP8AAP///yH5BAAAAAAALAAAAAABAAEAAAICRAEAOw=='), (ch) => ch.charCodeAt(0))
        dt.items.add(new File([gif], 'wave.gif', { type: 'image/gif' }))
        el.dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }))
      })
    await expect(view(page).locator('.chat-attach-tile[data-status="ready"]')).toHaveCount(5, { timeout: 10_000 })
    const wave = hub.uploads.find((u) => u.name.startsWith('wave'))
    expect([wave.name, wave.mime]).toEqual(['wave.jpg', 'image/jpeg'])
    const logo = hub.uploads.find((u) => u.name.startsWith('logo'))
    expect([logo.name, logo.mime]).toEqual(['logo.png', 'image/png'])
    const small = hub.uploads.find((u) => u.name.startsWith('small'))
    expect([small.name, small.mime]).toEqual(['small.jpg', 'image/jpeg'])
    expect(hub.uploads.some((u) => u.mime === 'image/webp' || u.mime === 'image/gif')).toBe(false)
  })

  test('a refused send gives the images back with the text; refused naming an image (conflict), that one is marked "Upload again", goes up again and the send goes', async ({ page }) => {
    const hub = await desktop(page)
    await view(page).locator('input[type=file]').setInputFiles([png('a.png'), png('b.png')])
    await expect(view(page).locator('.chat-attach-tile[data-status="ready"]')).toHaveCount(2)
    hub.sendRefusals.push({ code: 'invalid', error: 'over the inline budget' })
    await view(page).locator('.chat-input').fill('two pictures')
    await view(page).locator('.chat-input').press('Enter')
    // Refused: the text and both images are back, still uploaded.
    await expect(view(page).locator('.chat-input')).toHaveValue('two pictures')
    await expect(view(page).locator('.chat-attach-tile[data-status="ready"]')).toHaveCount(2)
    const id = (name) => hub.uploads.find((u) => u.name === name)?.id
    // Sent again; refused naming b.png (claimed by another message).
    hub.sendRefusals.push({ code: 'conflict', error: 'sent with another message', attachments: [id('b.png')] })
    await view(page).locator('.chat-input').press('Enter')
    const b = view(page).locator('.chat-attach-tile', { hasText: 'b.png' })
    await expect(b).toHaveAttribute('data-status', 'stale')
    await expect(view(page).locator('.chat-attach-tile', { hasText: 'a.png' })).toHaveAttribute('data-status', 'ready')
    await expect(view(page).locator('.chat-input')).toHaveValue('two pictures')
    // Sending now says what to do, and sends nothing.
    await view(page).locator('.chat-input').press('Enter')
    await expect(view(page).getByRole('alert')).toContainText('Upload the marked image again, or remove it.')
    const before = hub.uploads.length
    await b.getByRole('button', { name: 'Upload again: b.png' }).click()
    await expect(b).toHaveAttribute('data-status', 'ready')
    expect(hub.uploads.length).toBe(before + 1) // from the kept blob, as a new upload
    const fresh = hub.uploads.at(-1).id
    await view(page).locator('.chat-input').press('Enter')
    await expect.poll(() => sends(hub).length).toBe(3) // two refused, then this one (the blocked Enter sent nothing)
    await expect(view(page).locator('.chat-attach-image img')).toHaveCount(2)
    expect(sends(hub).at(-1).attachments).toEqual([id('a.png'), fresh])
    await expect(view(page).locator('.chat-attach-tile')).toHaveCount(0)
  })

  test('an image pasted while the text box is not focused (or dropped beside the chat) still becomes an attachment, never "not available"', async ({ page }) => {
    const hub = await desktop(page)
    await view(page).locator('.chat-scroll').click()
    await page.evaluate((b64) => {
      const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0))
      const dt = new DataTransfer()
      dt.items.add(new File([bytes], 'outside.png', { type: 'image/png' }))
      document.body.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }))
    }, PNG.toString('base64'))
    await expect(view(page).locator('.chat-attach-tile', { hasText: 'outside.png' })).toHaveAttribute('data-status', 'ready')
    expect(hub.uploads.map((u) => u.name)).toEqual(['outside.png'])
    await expect(page.getByText('not available yet')).toHaveCount(0)
  })

  test('off until the hello says attachments: then the + opens the picker', async ({ page }) => {
    const hub = await desktop(page, { hello: { ...HELLO, attachments: false } })
    const attach = view(page).locator('.chat-comp-attach')
    await expect(attach).toHaveAttribute('data-off', 'true')
    await attach.click()
    await expect(view(page).getByRole('alert')).toContainText('not switched on yet')
    hub.sendHello({ attachments: true, limits: ATTACH_LIMITS })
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
    await expect(view(page).locator('.chat-attach-tile[data-status="ready"]')).toHaveCount(2)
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
    const two = view(page).locator('.chat-attach-tile', { hasText: 'two.txt' })
    await expect(two).toContainText('Not supported yet')
    await two.getByRole('button', { name: 'Remove two.txt' }).tap()
    await expect(view(page).locator('.chat-attach-tile')).toHaveCount(2)
    // Files alone can be sent.
    await view(page).locator('.chat-send-circle').tap()
    await expect.poll(() => sends(hub).length).toBe(1)
    const id = (name) => hub.uploads.find((u) => u.name === name)?.id
    expect(sends(hub)[0].attachments).toEqual([id('one.png'), id('three.png')])
    await expect(view(page).locator('.chat-attach-image')).toHaveCount(2)
  })
})

test.describe('undrawable', () => {
  test.use({ viewport: { width: 1280, height: 820 } })
  test('an image this browser cannot draw (a HEIC on a desktop) shows its kind, not a broken picture; its reason and a file\'s both stay in the line under the box', async ({ page }) => {
    await desktop(page)
    await view(page)
      .locator('input[type=file]')
      .setInputFiles([
        { name: 'IMG_0001.HEIC', mimeType: 'image/heic', buffer: Buffer.from([0, 0, 0, 24, 102, 116, 121, 112, 104, 101, 105, 99]) },
        txt('notes.txt'),
      ])
    const heic = view(page).locator('.chat-attach-tile', { hasText: 'IMG_0001.HEIC' })
    await expect(heic).toHaveAttribute('data-status', 'failed')
    await expect(heic.locator('.chat-attach-file')).toBeVisible()
    await expect(heic.locator('.chat-attach-file')).toHaveText('HEIC')
    await expect(heic.locator('.chat-attach-thumb')).toBeHidden()
    const alert = view(page).getByRole('alert')
    await expect(alert).toContainText('IMG_0001.HEIC: This HEIC photo cannot be converted')
    await expect(alert).toContainText('Files are not supported yet')
  })
})
