import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Replying to one message (reply/): a swipe to the right on a phone, the
// right-click menu on a computer; the quote over the composer, sent with the
// message and shown in it.

const T0 = Date.now() - 600_000
const DIR = process.env.EVIDENCE_DIR || 'test-results/reply'
const VIDEO = 'med' + '2'.repeat(32)
const item = (id, pos, type, payload, runId = 'r0') => ({ id, threadId: 't_a', runId, pos, type, status: 'completed', payload, startedAt: T0, completedAt: T0, updatedAt: T0 })

async function open(page) {
  await page.route('**/api/media/*', (r) => r.fulfill({ status: 404, body: '' }))
  const hub = await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 }] })
  hub.items.set('t_a', [
    item('u0', 1, 'user_message', { text: 'show me the reload', intent: 'turn', sender: { kind: 'human' } }),
    item('a0', 2, 'assistant_message', { text: 'The **pistol** reload is done, see [the page](http://x.test/).', final: true }),
    item('v0', 3, 'media', { file: { id: VIDEO, name: 'reload.mp4', mime: 'video/mp4', size: 1000, kind: 'video' }, caption: 'New pistol reload' }),
    item('u1', 4, 'user_message', { text: 'and the code', intent: 'turn', sender: { kind: 'human' } }, 'r1'),
    item('w1', 5, 'assistant_message', { text: 'Looking at the magazine first.' }, 'r1'),
    item('c1', 6, 'command', { input: 'ls', exitCode: 0 }, 'r1'),
    item('a1', 7, 'assistant_message', { text: `Code:\n\n\`\`\`\n${'const wide = 1; '.repeat(30)}\n\`\`\`\n\nEnd.`, final: true }, 'r1'),
    item('u2', 8, 'user_message', { text: 'what about it?', intent: 'turn', sender: { kind: 'human' }, replyTo: { itemId: 'w1', from: 'agent', text: 'Looking at the magazine first.' } }, 'r2'),
    item('a2', 9, 'assistant_message', { text: 'It is fine.', final: true }, 'r2'),
  ])
  hub.runs.set('t_a', ['r0', 'r1', 'r2'].map((id, i) => ({ id, threadId: 't_a', ordinal: i + 1, userItemId: `u${i}`, status: 'completed', origin: 'human', hop: 0, requestedAt: T0, startedAt: T0, completedAt: T0 + 1000 })))
  await page.goto('/')
  await page.locator('.nav-card, .ph-row', { hasText: 'Alpha' }).first().click()
  await expect(row(page, 'a1')).toBeVisible()
  return hub
}
const row = (page, id) => page.locator(`.chat-row[data-item-id="${id}"]`)
const chip = (page) => page.locator('.chat-composer-area > .chat-reply')
const sent = (hub) => hub.commands.filter((c) => c.type === 'message.send').map((c) => [c.text, c.replyTo ?? null])

test.describe('computer', () => {
  test('right-click on a message: Reply quotes it, and it is sent with the message', async ({ page }) => {
    const hub = await open(page)
    await row(page, 'a0').locator('p').first().click({ button: 'right', position: { x: 10, y: 8 } })
    const menu = page.getByRole('menu', { name: 'Message' })
    await expect(menu.getByRole('menuitem')).toHaveText(['Reply', 'Copy text'])
    await page.screenshot({ path: `${DIR}/menu.png` })
    await menu.getByRole('menuitem', { name: 'Reply' }).click()
    await expect(menu).toHaveCount(0)
    await expect(chip(page)).toContainText('The pistol reload is done, see the page.')
    await expect(page.locator('.chat-input')).toBeFocused()
    await page.keyboard.type('make it faster')
    await page.screenshot({ path: `${DIR}/composer.png` })
    await page.keyboard.press('Enter')
    await expect.poll(() => sent(hub)).toEqual([['make it faster', 'a0']])
    await expect(chip(page)).toHaveCount(0)
    // The message carries its quote; a tap on it goes to the message.
    const quote = page.locator('.chat-row[data-type="user_message"] .chat-reply').last()
    await expect(quote).toContainText('The pistol reload is done')
    await quote.getByRole('button').click()
    await expect(row(page, 'a0')).toHaveAttribute('data-flash', '')
    await page.screenshot({ path: `${DIR}/sent.png` })
    // The next one is a plain message.
    await page.locator('.chat-input').fill('thanks')
    await page.locator('.chat-input').press('Enter')
    await expect.poll(() => sent(hub)).toEqual([['make it faster', 'a0'], ['thanks', null]])
  })

  test('a video and one’s own message; Escape and × stop it; a link keeps its own menu', async ({ page }) => {
    await open(page)
    await row(page, 'v0').locator('video').click({ button: 'right' })
    await expect(page.getByRole('menuitem')).toHaveText(['Reply', 'Copy text', 'Download'])
    await page.getByRole('menuitem', { name: 'Reply' }).click()
    await expect(chip(page)).toContainText('New pistol reload')
    await expect(chip(page).locator('video')).toHaveCount(1)
    await page.keyboard.press('Escape')
    await expect(chip(page)).toHaveCount(0)
    await row(page, 'u0').locator('.chat-bubble').click({ button: 'right' })
    await page.keyboard.press('Enter')
    await expect(chip(page)).toContainText('You')
    await page.getByRole('button', { name: 'Stop replying to this message' }).click()
    await expect(chip(page)).toHaveCount(0)
    await row(page, 'a0').getByRole('link').click({ button: 'right' })
    await expect(page.getByRole('menu', { name: 'Message' })).toHaveCount(0)
  })

  test('a quote of a message folded in its turn opens the turn', async ({ page }) => {
    await open(page)
    await expect(row(page, 'w1')).toHaveCount(0)
    await row(page, 'u2').locator('.chat-reply').getByRole('button').click()
    await expect(row(page, 'w1')).toHaveAttribute('data-flash', '')
    await expect(row(page, 'w1')).toBeInViewport()
  })

  test('a reply the hub refuses comes back with its quote', async ({ page }) => {
    const hub = await open(page)
    hub.sendRefusals = [{ code: 'busy', error: 'The machine is busy.' }]
    await row(page, 'a0').locator('p').first().click({ button: 'right', position: { x: 10, y: 8 } })
    await page.getByRole('menuitem', { name: 'Reply' }).click()
    await page.keyboard.type('again')
    await page.keyboard.press('Enter')
    await expect(page.locator('.chat-banner-error')).toContainText('The machine is busy')
    await expect(page.locator('.chat-input')).toHaveValue('again')
    await expect(chip(page)).toContainText('The pistol reload')
  })
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  // A finger, through the browser's own touch input (it scrolls too).
  async function drag(page, box, dx, dy, { hold = null } = {}) {
    const cdp = await page.context().newCDPSession(page)
    const x = box.x + 40
    const y = box.y + Math.min(20, box.height / 2)
    const at = (i) => [{ x: x + (dx * i) / 8, y: y + (dy * i) / 8 }]
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: at(0) })
    for (let i = 1; i <= 8; i++) await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: at(i) })
    if (hold) await hold()
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
  }

  test('a swipe to the right replies, to words and to a video', async ({ page }) => {
    const hub = await open(page)
    const field = page.locator('.chat-input')
    const before = await field.boundingBox()
    await row(page, 'a0').evaluate((el) => el.scrollIntoView({ block: 'center' }))
    await drag(page, await row(page, 'a0').boundingBox(), 110, 6, {
      hold: async () => {
        await expect(row(page, 'a0')).toHaveAttribute('data-swiping', 'armed')
        const moved = await row(page, 'a0').locator('p').first().evaluate((el) => el.getBoundingClientRect().left - el.closest('.chat-row').getBoundingClientRect().left)
        expect(moved).toBeGreaterThan(50)
        await page.screenshot({ path: `${DIR}/swipe.png` })
      },
    })
    await expect(chip(page)).toContainText('The pistol reload is done')
    await expect(row(page, 'a0')).not.toHaveAttribute('data-swiping', /./)
    await expect(page.locator('.chat-input')).toBeFocused()
    await page.screenshot({ path: `${DIR}/phone-composer.png` })
    // The box to type in keeps its place and size, under the quote.
    const after = await field.boundingBox()
    expect(Math.abs(after.width - before.width)).toBeLessThan(2)
    expect(Math.abs(after.height - before.height)).toBeLessThan(2)
    const quoteBox = await chip(page).boundingBox()
    expect(quoteBox.y + quoteBox.height).toBeLessThanOrEqual(after.y)
    // Another swipe replaces it.
    await row(page, 'v0').scrollIntoViewIfNeeded()
    await drag(page, await row(page, 'v0').boundingBox(), 100, 0)
    await expect(chip(page)).toContainText('New pistol reload')
    await page.locator('.chat-input').fill('slower')
    await page.getByRole('button', { name: /^Send/ }).click()
    await expect.poll(() => sent(hub)).toEqual([['slower', 'v0']])
  })

  test('a short swipe, a scroll, a swipe left and wide code do not reply', async ({ page }) => {
    await open(page)
    const box = () => row(page, 'a0').boundingBox()
    await drag(page, await box(), 35, 0)
    await drag(page, await box(), 20, -120)
    await drag(page, await box(), -110, 0)
    await row(page, 'a1').scrollIntoViewIfNeeded()
    await drag(page, await row(page, 'a1').locator('pre').first().boundingBox(), 110, 0)
    await page.waitForTimeout(250)
    await expect(chip(page)).toHaveCount(0)
    await expect(page.locator('[data-swiping]')).toHaveCount(0)
  })
})
