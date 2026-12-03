import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// The owner: "there is something wrong with the scrolling of the terminal,
// sometimes it doesn't work" (iPhone, home-screen app). A terminal with
// scrollback is scrolled by a REAL touch drag (CDP Input.dispatchTouchEvent:
// hit-testing, touch-action and the browser's own panning all apply, unlike a
// TouchEvent dispatched on the element) in the states he goes through: fresh,
// after a chat and back, after the keyboard opens and closes, with a second
// terminal, after the list and back. And by the wheel on desktop.

const threads = () => [{ ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'devbox' }]
const term = (page) => page.locator('.term-host[data-active="true"]')
const viewportY = (page) => page.evaluate(() => document.querySelector('.term-host[data-active="true"]')?._terminal?.buffer.active.viewportY ?? -1)
const bufferText = (page) =>
  page.evaluate(() => {
    const b = document.querySelector('.term-host[data-active="true"]')?._terminal?.buffer.active
    let out = ''
    for (let i = 0; b && i < b.length; i++) out += (b.getLine(i)?.translateToString(true) || '') + '\n'
    return out
  })

async function clean(page) {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
  })
}

// A real finger drag from (x, y0) to (x, y1).
async function drag(page, cdp, x, y0, y1, steps = 10) {
  const point = (y) => [{ x, y, id: 1, radiusX: 4, radiusY: 4, force: 1 }]
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: point(y0) })
  for (let i = 1; i <= steps; i++) {
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: point(y0 + ((y1 - y0) * i) / steps) })
    await page.waitForTimeout(16)
  }
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
}

// Fill the active terminal with scrollback; leave it at the bottom.
async function fill(page, mark) {
  const ta = term(page).locator('textarea')
  await ta.focus()
  await page.keyboard.type(`echo ${mark}`)
  await page.keyboard.press('Enter')
  await expect.poll(() => bufferText(page), { timeout: 15_000 }).toContain(mark)
  await page.keyboard.type('storm 300')
  await page.keyboard.press('Enter')
  await expect.poll(() => viewportY(page), { timeout: 15_000 }).toBeGreaterThan(50)
  await page.evaluate(() => document.activeElement?.blur())
}

// Drag down (older lines) then up; both must move the view.
async function expectTouchScrolls(page, cdp, label) {
  const box = await term(page).boundingBox()
  const x = box.x + box.width / 2
  const before = await viewportY(page)
  await drag(page, cdp, x, box.y + 120, box.y + box.height - 120)
  await expect.poll(() => viewportY(page), { message: `${label}: a drag down scrolls back` }).toBeLessThan(before)
  const up = await viewportY(page)
  await drag(page, cdp, x, box.y + box.height - 120, box.y + 120)
  await expect.poll(() => viewportY(page), { message: `${label}: a drag up scrolls forward` }).toBeGreaterThan(up)
}

async function openTerminal(page) {
  await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
  await page.locator('.ph-new-term').tap()
  await page.selectOption('#modal-host', 'devbox-1')
  await page.locator('[data-act="connect"]').tap()
  await expect(term(page)).toBeVisible()
  await expect.poll(() => term(page).getAttribute('data-state').catch(() => null), { timeout: 15_000 }).not.toBe('connecting')
}

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('touch scroll in a terminal, through the states the owner goes through', async ({ page }) => {
    await clean(page)
    await liveHub(page, { threads: threads(), hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
    await page.goto('/')
    const cdp = await page.context().newCDPSession(page)
    await openTerminal(page)
    await fill(page, 'FIRST-MARK')
    await expectTouchScrolls(page, cdp, 'fresh terminal')

    // To a chat and back.
    await page.locator('.side-back').tap()
    await page.getByRole('button', { name: 'Chats', exact: true }).tap()
    await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
    await expect(page.locator('.chat-host[data-active="true"]')).toBeVisible()
    await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap()
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-term-row').first().tap()
    await expect(term(page)).toBeVisible()
    await expectTouchScrolls(page, cdp, 'after a chat and back')

    // The keyboard opens and closes (keypad.js pins the page to the visible viewport).
    await term(page).locator('textarea').focus()
    await page.setViewportSize({ width: 390, height: 844 - 336 })
    await page.waitForTimeout(300)
    await page.setViewportSize({ width: 390, height: 844 })
    await page.evaluate(() => document.activeElement?.blur())
    await page.waitForTimeout(300)
    await expectTouchScrolls(page, cdp, 'after the keyboard opened and closed')

    // A second terminal, then back to the first.
    await page.locator('.side-back').tap()
    await page.locator('.ph-new-term').tap()
    await page.selectOption('#modal-host', 'devbox-1')
    await page.locator('[data-act="connect"]').tap()
    await expect(page.locator('.term-host')).toHaveCount(2)
    await fill(page, 'SECOND-MARK')
    await expectTouchScrolls(page, cdp, 'the second terminal')
    await page.locator('.side-back').tap()
    await page.locator('.ph-term-row').first().tap()
    await expectTouchScrolls(page, cdp, 'the first terminal again')

    // The list, Settings, and back.
    await page.locator('.side-back').tap()
    await page.getByRole('button', { name: 'Settings', exact: true }).tap()
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-term-row').first().tap()
    await expectTouchScrolls(page, cdp, 'after Settings and back')
  })
})

test('desktop: the wheel scrolls a terminal, after a chat and back', async ({ page }) => {
  await clean(page)
  await liveHub(page, { threads: threads(), hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
  await page.goto('/')
  await page.locator('#side [data-shelf="terminals"]').getByRole('button', { name: 'New terminal' }).click()
  await page.selectOption('#modal-host', 'devbox-1')
  await page.click('[data-act="connect"]')
  await expect(term(page)).toBeVisible()
  await fill(page, 'DESK-MARK')
  const wheel = async (label) => {
    const b = await term(page).boundingBox()
    await page.mouse.move(b.x + b.width / 2, b.y + b.height / 2)
    const before = await viewportY(page)
    await page.mouse.wheel(0, -600)
    await expect.poll(() => viewportY(page), { message: `${label}: wheel up` }).toBeLessThan(before)
    const up = await viewportY(page)
    await page.mouse.wheel(0, 600)
    await expect.poll(() => viewportY(page), { message: `${label}: wheel down` }).toBeGreaterThan(up)
  }
  await wheel('fresh')
  await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
  await page.locator('#side [data-shelf="terminals"] .nav-slim[data-state]').first().click()
  await wheel('after a chat and back')
})

// Inside tmux the terminal is on the ALTERNATE screen (no local scrollback):
// a swipe reaches tmux only as what xterm sends for a wheel there. With
// tmux's mouse off (the default, and so on a machine with no ~/.tmux.conf
// saying otherwise) xterm sends Up/Down arrow keys: at a shell prompt a swipe
// walks the shell's history instead of scrolling. With mouse reporting on (a
// program that asks for it, like Claude Code, or tmux with mouse on) it sends
// wheel reports, which scroll. This records both.
test.describe('phone, inside a full-screen program', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('what a swipe sends on the alternate screen: arrow keys without mouse reporting, wheel reports with it', async ({ page }) => {
    await clean(page)
    await liveHub(page, { threads: threads(), hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
    await page.goto('/')
    const cdp = await page.context().newCDPSession(page)
    await openTerminal(page)
    await fill(page, 'ALT-MARK')
    // Record what the terminal sends to the far side.
    await page.evaluate(() => {
      const t = document.querySelector('.term-host[data-active="true"]')._terminal
      window.__sent = []
      t.onData((d) => window.__sent.push(d))
    })
    const sent = () => page.evaluate(() => window.__sent.join(''))
    const swipeDown = async () => {
      const box = await term(page).boundingBox()
      await drag(page, cdp, box.x + box.width / 2, box.y + 150, box.y + box.height - 150)
    }
    // The alternate screen, as tmux puts it up; no mouse reporting.
    await page.evaluate(() => document.querySelector('.term-host[data-active="true"]')._terminal.write('\x1b[?1049h\x1b[H\x1b[2Jtmux-like screen\r\n'))
    await page.waitForTimeout(200)
    await swipeDown()
    await expect.poll(sent).toMatch(/\x1b(\[|O)A/) // Up arrow: the shell's history, not a scroll
    // Mouse reporting on (SGR), as Claude Code or tmux with mouse on asks.
    await page.evaluate(() => {
      window.__sent = []
      document.querySelector('.term-host[data-active="true"]')._terminal.write('\x1b[?1000h\x1b[?1006h')
    })
    await page.waitForTimeout(200)
    await swipeDown()
    await expect.poll(sent).toMatch(/\x1b\[<64;\d+;\d+M/) // wheel-up report: tmux scrolls (copy-mode)
    expect(await sent()).not.toMatch(/\x1b(\[|O)A/)
  })
})
