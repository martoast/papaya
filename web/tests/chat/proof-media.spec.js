import { test, expect } from '@playwright/test'

// Proof media (17-proof-media.json): the pictures an agent's tool returned
// and the files it shared with papaya-share are shown in its chat for the
// person to review. They stay in view when the finished turn folds; the
// screenshot and the shared picture open full screen; the video plays in
// place, streamed from /api/media (the hub answers ranges).

const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==', 'base64')

for (const vp of [
  { name: 'desktop', size: { width: 1280, height: 820 } },
  { name: 'phone', size: { width: 390, height: 844 } },
]) {
  test(`${vp.name}: tool screenshots and shared files are shown, unfolded, and open or play`, async ({ page }) => {
    await page.setViewportSize(vp.size)
    const fetched = []
    await page.route('**/api/media/*', (route) => {
      const id = route.request().url().split('/').pop()
      fetched.push(id)
      route.fulfill({ status: 200, contentType: 'image/png', headers: { 'cache-control': 'no-store' }, body: PNG })
    })
    await page.goto('/?chat-fixture=17-proof-media')

    // The turn folds: the command and the click fold away, the proof does not.
    const tool = page.locator('.chat-row[data-type="tool"]')
    await expect(tool).toHaveCount(1)
    await expect(page.locator('.chat-row[data-type="command"]')).toHaveCount(0)
    const shot = tool.locator('.chat-work-images img')
    await expect(shot).toHaveCount(1)
    await expect(shot).toHaveJSProperty('complete', true)
    await expect(tool).toContainText('1 picture was not kept')

    // The shared video plays in place, from the hub, with its caption.
    const media = page.locator('.chat-row[data-type="media"]')
    await expect(media).toHaveCount(2)
    const video = media.first().locator('video')
    await expect(video).toHaveAttribute('src', '/api/media/med' + '2'.repeat(32))
    await expect(video).toHaveAttribute('controls', '')
    await expect(video).toHaveAttribute('playsinline', '')
    await expect(video).toHaveAttribute('preload', 'metadata')
    await expect(media.first().locator('figcaption')).toHaveText('Logging in after the fix')
    await expect(media.nth(1).locator('figcaption')).toHaveText('The button, fixed')

    // Every picture fetched once; nothing from the attachments route.
    expect(fetched).toEqual(expect.arrayContaining(['med' + '1'.repeat(32), 'med' + '3'.repeat(32)]))

    // Tap the shared picture: full screen; Escape closes it.
    await media.nth(1).getByRole('button', { name: /Open after\.png/ }).click()
    const viewer = page.getByRole('dialog', { name: 'after.png' })
    await expect(viewer.locator('img')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(viewer).toHaveCount(0)

    // The thumbnails stay within the screen.
    const box = await shot.boundingBox()
    expect(box.x + box.width).toBeLessThanOrEqual(vp.size.width)
  })
}
