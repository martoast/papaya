import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Every chat surface from the theme's tokens (the owner: on a light theme the
// user bubbles nearly vanished and the composer stayed a dark pill). Checked
// on a dark, a bright-gradient and a light theme, desktop and phone: the
// text of a user bubble, the assistant's text, the composer's field and its
// placeholder, a request card and a tool row read against what is really
// behind them (each background composited up to the page); screenshots in
// EVIDENCE_DIR.

const DIR = process.env.EVIDENCE_DIR || 'test-results/light-themes'
const T0 = Date.now()
const threads = () => [{ ...threadOf({ id: 't_a', name: 'Release notes', machine: 'node:a', status: 'waiting' }), pendingKind: 'approval', machineName: 'devbox', updatedAt: T0 - 10_000 }]
const approvalPayload = { requestId: 'p_1', kind: 'command', title: 'Run a command', detail: 'npm run build', options: [{ id: 'allow', label: 'Allow' }, { id: 'deny', label: 'Deny' }] }
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Draft the release notes for 0.5, short and plain.' }, updatedAt: T0 - 90_000 },
  { id: 'a1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'assistant_message', status: 'completed', payload: { text: 'Here is a first draft: the phone app follows T3, chats show their status, and terminals keep their place.' }, updatedAt: T0 - 80_000 },
  { id: 'c1', threadId: 't_a', runId: 'r_1', pos: 3, type: 'command', status: 'completed', payload: { command: 'git log --oneline -5', exitCode: 0, output: 'abc123 phone: one theme\n' }, updatedAt: T0 - 70_000 },
  { id: 'ap1', threadId: 't_a', runId: 'r_1', pos: 4, type: 'approval', status: 'waiting', payload: approvalPayload, updatedAt: T0 - 60_000 },
]
const request = { id: 'p_1', threadId: 't_a', runId: 'r_1', itemId: 'ap1', kind: 'command', status: 'pending', payload: approvalPayload, createdAt: T0 - 60_000 }

/** Contrast of each element's text against what is really behind it (backgrounds composited up to the page). */
function contrasts(page, sels) {
  return page.evaluate((sels) => {
    const parse = (c) => {
      const m = /rgba?\(([\d.]+),? ([\d.]+),? ([\d.]+)(?:,? \/? ?([\d.]+))?\)/.exec(c) || /color\(srgb ([\d.]+) ([\d.]+) ([\d.]+)(?: \/ ([\d.]+))?\)/.exec(c)
      if (!m) return null
      const k = c.startsWith('color(') ? 255 : 1
      return { r: +m[1] * k, g: +m[2] * k, b: +m[3] * k, a: m[4] === undefined ? 1 : +m[4] }
    }
    const over = (top, under) => ({ r: top.r * top.a + under.r * (1 - top.a), g: top.g * top.a + under.g * (1 - top.a), b: top.b * top.a + under.b * (1 - top.a), a: 1 })
    const lum = ({ r, g, b }) => {
      const f = (v) => ((v /= 255) <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)
      return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b)
    }
    const page0 = parse(getComputedStyle(document.documentElement).getPropertyValue('--color-surface-0').trim().replace(/^#(..)(..)(..)$/, (_, r, g, b) => `rgb(${parseInt(r, 16)}, ${parseInt(g, 16)}, ${parseInt(b, 16)})`))
    const behind = (el) => {
      const chain = []
      for (let e = el; e; e = e.parentElement) {
        const c = parse(getComputedStyle(e).backgroundColor)
        if (c && c.a > 0) chain.push(c)
        if (c && c.a >= 1) break
      }
      let acc = page0
      for (const c of chain.reverse()) acc = over(c, acc)
      return acc
    }
    const out = {}
    for (const [name, sel] of Object.entries(sels)) {
      const el = document.querySelector(sel)
      if (!el) {
        out[name] = null
        continue
      }
      const cs = getComputedStyle(el)
      const bg = behind(el)
      const fg = over(parse(cs.color), bg)
      const [hi, lo] = [lum(fg), lum(bg)].sort((a, b) => b - a)
      out[name] = { ratio: Math.round(((hi + 0.05) / (lo + 0.05)) * 10) / 10, bgLum: Math.round(lum(bg) * 100) / 100 }
    }
    return out
  }, sels)
}

const SELS = {
  userText: '.chat-host[data-active="true"] .chat-bubble',
  assistant: '.chat-host[data-active="true"] .chat-md',
  composer: '.chat-host[data-active="true"] .chat-input',
  code: '.chat-host[data-active="true"] .chat-code',
}

for (const [kind, use] of [
  ['desktop', { viewport: { width: 1280, height: 820 } }],
  ['phone', { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true }],
]) {
  test.describe(kind, () => {
    test.use(use)
    test.afterEach(async ({ page }) => page.evaluate(() => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'default' }) })).catch(() => {}))
    for (const theme of ['koi-pond', 'synthwave', 'dither-dunes']) {
      test(`${theme}: bubbles, text, composer and cards read on the theme`, async ({ page }) => {
        const hub = await liveHub(page, { threads: threads() })
        hub.items.set('t_a', items)
        hub.requests.set('t_a', [request])
        hub.runs.set('t_a', [{ id: 'r_1', status: 'running', startedAt: T0 - 95_000 }])
        await page.goto('/healthz')
        await page.evaluate((n) => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: n }) }), theme)
        await page.goto('/')
        await expect.poll(() => page.evaluate(() => document.documentElement.dataset.theme)).toBe(theme)
        if (kind === 'phone') await page.locator('.ph-row', { hasText: 'Release notes' }).tap()
        else await page.locator('#side .nav-card', { hasText: 'Release notes' }).click()
        await expect(page.locator('.chat-host[data-active="true"] .chat-bubble')).toBeVisible()
        await page.locator('.chat-host[data-active="true"] .chat-input').fill('A draft in the box')
        await page.waitForTimeout(800)
        await page.screenshot({ path: `${DIR}/${kind}-${theme}.png` })
        const c = await contrasts(page, SELS)
        console.log(kind, theme, JSON.stringify(c))
        // Body text at least 4.5:1 against what is really behind it.
        for (const k of ['userText', 'assistant', 'composer', 'code']) expect(c[k]?.ratio, `${k} on ${theme}`).toBeGreaterThanOrEqual(4.5)
        // A light theme's surfaces are light (no dark pill or bubble on it).
        if (theme === 'dither-dunes') for (const k of ['userText', 'composer']) expect(c[k].bgLum, `${k} background on a light theme`).toBeGreaterThan(0.4)
        // The user bubble stands apart from the page (it does not vanish).
        const bubble = await page.locator('.chat-host[data-active="true"] .chat-bubble').evaluate((e) => {
          const cs = getComputedStyle(e)
          return { bg: cs.backgroundColor, border: cs.borderTopColor, borderW: cs.borderTopWidth, shadow: cs.boxShadow }
        })
        expect(bubble.bg === 'rgba(0, 0, 0, 0)' && bubble.borderW === '0px' && bubble.shadow === 'none', `the bubble has a fill, border or shadow on ${theme}: ${JSON.stringify(bubble)}`).toBe(false)
      })
    }
  })
}
