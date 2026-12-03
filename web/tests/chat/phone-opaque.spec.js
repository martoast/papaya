import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// The owner, on his phone after the tint change:
// (1) the home (the list where a chat or terminal is picked) is a solid page:
//     the theme's surface colour, opaque; nothing of the chat or terminal kept
//     under it shows through or can be hit;
// (2) the chat page's header has no band of its own: the page's surface (the
//     theme's tint over its scene) runs to the top, Back and the actions are
//     glass capsules in the theme's colours.
// With a scene, dark (koi-pond), a bright gradient (synthwave) and light
// (dither-dunes); screenshots in EVIDENCE_DIR for the owner.

const DIR = process.env.EVIDENCE_DIR || 'test-results/phone-opaque'
const T0 = Date.now()
const threads = () => [{ ...threadOf({ id: 't_a', name: 'Release notes', machine: 'node:a', cwd: '/home/dev/projects/site' }), machineName: 'devbox', updatedAt: T0 - 60_000 }]
const items = Array.from({ length: 30 }, (_, i) => [
  { id: `u${i}`, threadId: 't_a', runId: `r_${i}`, pos: i * 10 + 1, type: 'user_message', status: 'completed', payload: { text: `Question ${i + 1}: what changed in the release notes for part ${i + 1}?` }, updatedAt: T0 - 90_000 + i },
  { id: `a${i}`, threadId: 't_a', runId: `r_${i}`, pos: i * 10 + 2, type: 'assistant_message', status: 'completed', payload: { text: `Part ${i + 1}: the phone app now follows T3, chats show their status, and terminals keep their place. Nothing else moved in this part.` }, updatedAt: T0 - 80_000 + i },
]).flat()

const alpha = (css) => {
  if (!css || css === 'transparent') return 0
  const m = /\/\s*([\d.]+%?)\s*\)$/.exec(css) || /^rgba\([^)]*,\s*([\d.]+)\)$/.exec(css)
  if (!m) return 1
  return m[1].endsWith('%') ? parseFloat(m[1]) / 100 : parseFloat(m[1])
}

async function setTheme(page, name) {
  await page.evaluate((n) => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: n }) }), name)
}

/** The home in front: opaque, and nothing of the pages under it visible or hit-testable. */
async function homeIsSolid(page) {
  const r = await page.evaluate(() => {
    const side = document.querySelector('#side')
    const stack = document.querySelector('#stack')
    const points = [
      [195, 120],
      [195, 420],
      [60, 700],
      [330, 780],
    ]
    const under = points.flatMap(([x, y]) => document.elementsFromPoint(x, y)).filter((e) => stack.contains(e))
    return {
      side: getComputedStyle(side).backgroundColor,
      ph: getComputedStyle(side.querySelector('.ph')).backgroundColor,
      tabbar: getComputedStyle(side.querySelector('.ph-tabbar')).backgroundColor,
      stackVisibility: getComputedStyle(stack).visibility,
      chatHosts: [...stack.querySelectorAll('.chat-host, .term-host')].map((e) => getComputedStyle(e).visibility),
      under: under.length,
    }
  })
  expect(alpha(r.side)).toBe(1)
  expect(alpha(r.ph)).toBe(1)
  expect(alpha(r.tabbar)).toBe(1)
  expect(r.stackVisibility).toBe('hidden')
  expect(r.chatHosts.every((v) => v === 'hidden')).toBe(true)
  expect(r.under).toBe(0)
}

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
test.afterEach(async ({ page }) => setTheme(page, 'default').catch(() => {}))

for (const theme of ['koi-pond', 'synthwave', 'dither-dunes']) {
  test(`${theme}: the home is solid over a chat and over a terminal; the chat header has no band`, async ({ page }) => {
    test.setTimeout(90_000)
    const hub = await liveHub(page, { threads: threads(), linkedTerminal: false, hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
    hub.items.set('t_a', items)
    hub.runs.set('t_a', items.filter((x) => x.type === 'user_message').map((x) => ({ id: x.runId, status: 'completed', startedAt: T0 - 90_000, completedAt: T0 - 70_000 })))
    await page.goto('/healthz')
    await setTheme(page, theme)
    await page.goto('/')
    await expect.poll(() => page.evaluate(() => document.documentElement.dataset.backdrop ?? null), { timeout: 10_000 }).toBe('on')
    await page.waitForTimeout(1500)

    // The chat: its header at the top of a long chat, and mid-scroll.
    await page.locator('.ph-row', { hasText: 'Release notes' }).tap()
    const view = page.locator('.chat-host[data-active="true"]')
    await expect(view.locator('.chat-header')).toBeVisible()
    await page.waitForTimeout(800)
    const head = await view.locator('.chat-header').evaluate((h) => {
      const cs = getComputedStyle(h)
      return { bg: cs.backgroundColor, image: cs.backgroundImage, filter: cs.backdropFilter || cs.webkitBackdropFilter || 'none', shadow: cs.boxShadow, back: getComputedStyle(h.querySelector('.chat-back')).backgroundColor }
    })
    expect(alpha(head.bg)).toBe(0)
    expect(head.image).toBe('none')
    expect(head.filter).toBe('none')
    expect(head.shadow).toBe('none')
    // Back is glass: a see-through tint, not a solid chip.
    expect(alpha(head.back)).toBeGreaterThan(0)
    expect(alpha(head.back)).toBeLessThan(0.5)
    await view.locator('.chat-scroll').evaluate((s) => (s.scrollTop = 0))
    await page.waitForTimeout(400)
    await page.screenshot({ path: `${DIR}/${theme}-chat-top.png` })
    await view.locator('.chat-scroll').evaluate((s) => (s.scrollTop = s.scrollHeight / 2))
    await page.waitForTimeout(400)
    await page.screenshot({ path: `${DIR}/${theme}-chat-mid.png` })

    // Home over that chat.
    await view.getByRole('button', { name: 'Back to chats' }).tap()
    await page.waitForTimeout(500)
    await homeIsSolid(page)
    await page.screenshot({ path: `${DIR}/${theme}-home-over-chat.png` })

    // Home over a terminal.
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-new-term').tap()
    await page.selectOption('#modal-host', 'devbox-1')
    await page.locator('[data-act="connect"]').tap()
    await page.locator('.term-host[data-active="true"]').waitFor()
    await page.waitForTimeout(1000)
    await page.screenshot({ path: `${DIR}/${theme}-terminal.png` })
    await page.locator('.side-back').tap()
    await page.waitForTimeout(500)
    await homeIsSolid(page)
    await page.screenshot({ path: `${DIR}/${theme}-home-over-terminal.png` })
  })
}
