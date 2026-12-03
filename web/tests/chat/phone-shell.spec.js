import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

// The page around the chat on a phone (audit A1, A2, A4; 18-mobile 18.1):
// a launch never shows the old page first; the phone is full-bleed with no
// glow, card or scene behind the list or a chat; the terminals' toasts show
// only with a terminal in front.

const threads = () => [{ ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'devbox' }]

async function clean(page) {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
    // The default theme (no scene), whatever an earlier spec left.
    await fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'default' }) })
  })
}

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('a launch with chat on never shows the old page: no top bar, no terminal empty state, no keys dock while it loads', async ({ page }) => {
    await clean(page)
    await page.evaluate(() => localStorage.setItem('papaya.chat.mode', 'on'))
    await liveHub(page, { threads: threads() })
    // Hold the capabilities answer: the page has painted without knowing.
    let release
    const held = new Promise((r) => (release = r))
    await page.route('**/api/capabilities', async (route) => {
      await held
      await route.fallback()
    })
    await page.goto('/')
    await page.waitForTimeout(400)
    expect(await page.evaluate(() => document.documentElement.dataset.chat)).toBe('on')
    for (const id of ['#tabbar', '#empty-state', '#dock', '#resumable']) await expect(page.locator(id)).toBeHidden()
    release()
    await expect(page.locator('#side .ph-row', { hasText: 'Alpha' })).toBeVisible()
    await expect(page.locator('#tabbar')).toBeHidden()
  })

  test('the first launch learns the mode; chat off clears it and the plain page shows', async ({ page }) => {
    await clean(page)
    await liveHub(page, { threads: threads() })
    await page.goto('/')
    await expect(page.locator('#side .ph-row', { hasText: 'Alpha' })).toBeVisible()
    expect(await page.evaluate(() => localStorage.getItem('papaya.chat.mode'))).toBe('on')
    await page.unrouteAll({ behavior: 'ignoreErrors' })
    await page.goto('/')
    // The real dev server has chat off.
    await expect(page.locator('#tabbar')).toBeVisible()
    expect(await page.evaluate(() => [localStorage.getItem('papaya.chat.mode'), document.documentElement.dataset.chat ?? null])).toEqual(['off', null])
  })

  test('full-bleed: no glow, no inset card; the list and the chat reach the screen edges', async ({ page }) => {
    await clean(page)
    await liveHub(page, { threads: threads() })
    await page.goto('/')
    await expect(page.locator('#side .ph-row').first()).toBeVisible()
    await expect(page.locator('#ambient')).toBeHidden()
    const surface = await page.locator('#surface').evaluate((s) => {
      const r = s.getBoundingClientRect()
      const cs = getComputedStyle(s)
      return { x: r.x, w: r.width, radius: cs.borderTopLeftRadius }
    })
    expect(surface.x).toBe(0)
    expect(surface.w).toBe(390)
    expect(surface.radius).toBe('0px')
    await page.locator('#side .ph-row', { hasText: 'Alpha' }).tap()
    const chat = await page.locator('.chat-host[data-chat-tab-id="chat:t_a"]').boundingBox()
    expect(chat.x).toBe(0)
    expect(Math.round(chat.width)).toBe(390)
  })

  test('the terminals\' toasts (Reconnect, Copy) and the offline pill show only with a terminal in front', async ({ page }) => {
    await clean(page)
    await liveHub(page, { threads: threads() })
    await page.goto('/')
    await expect(page.locator('#side .ph-row').first()).toBeVisible()
    const force = () => page.evaluate(() => ['reconnect', 'offline-banner'].forEach((id) => { const e = document.getElementById(id); e.classList.remove('hidden'); e.classList.add('flex') }))
    await force()
    await expect(page.locator('#reconnect')).toBeHidden()
    await expect(page.locator('#offline-banner')).toBeHidden()
    await page.locator('#side .ph-row', { hasText: 'Alpha' }).tap()
    await force()
    await expect(page.locator('#reconnect')).toBeHidden()
    await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap()
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-new-term').tap()
    await page.locator('[data-act="connect"]').tap()
    await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
    await force()
    await expect(page.locator('#reconnect')).toBeVisible()
  })
})

test.describe('glass over a theme scene', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  test('with a scene on, the list and the chat wear the terminal\'s tint (no blur) and the stack is see-through; without one they are solid', async ({ page }) => {
    await clean(page)
    await liveHub(page, { threads: threads() })
    await page.goto('/')
    await expect(page.locator('#side .ph-row').first()).toBeVisible()
    const look = () =>
      page.evaluate(() => {
        const side = getComputedStyle(document.querySelector('.side'))
        const host = document.querySelector('.chat-host[data-active="true"]')
        // What a terminal wears over the scene, for comparison.
        const probe = document.createElement('div')
        probe.className = 'term-host'
        probe.style.position = 'fixed'
        document.body.append(probe)
        const term = getComputedStyle(probe).backgroundColor
        probe.remove()
        return {
          side: side.backgroundColor,
          sideBlur: side.backdropFilter || 'none',
          host: host ? getComputedStyle(host).backgroundColor : null,
          hostBlur: host ? getComputedStyle(host).backdropFilter || 'none' : null,
          term,
          stack: getComputedStyle(document.getElementById('stack')).backgroundColor,
        }
      })
    const plain = await look()
    await page.evaluate(() => (document.documentElement.dataset.backdrop = 'on'))
    const home = await look()
    expect(home.side).not.toBe(plain.side)
    expect(home.side).toBe(home.term)
    expect(home.sideBlur).toBe('none')
    expect(home.stack).toBe('rgba(0, 0, 0, 0)')
    await page.locator('#side .ph-row', { hasText: 'Alpha' }).tap()
    await expect(page.locator('.chat-host[data-active="true"]')).toBeVisible()
    const chat = await look()
    expect(chat.host).toBe(chat.term)
    expect(chat.hostBlur).toBe('none')
  })
})

test('desktop keeps the plain page with chat off and its empty state with chat on', async ({ page }) => {
  await clean(page)
  const { deleteThread, ...hello } = HELLO
  await liveHub(page, { threads: [], hello })
  await page.goto('/')
  await expect(page.locator('#side .nav')).toBeVisible()
  await expect(page.locator('#empty-state')).toBeVisible()
  await expect(page.locator('#ambient')).toBeVisible()
})
