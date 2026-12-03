import { test, expect } from '@playwright/test'
import { writeFileSync, mkdirSync } from 'node:fs'
import { liveHub, threadOf } from './live-hub.js'

// Tap-to-content when switching (the owner: switching should feel snappy).
// Timed in the page: from the click (after the finger lifts or the button is
// released) until the chat's last message is painted in the page in front. The stand-in hub answers a thread
// subscribe after 150 ms, about a phone's round trip over the tailnet. Writes
// test-results/switch-timing/<label>.json; the numbers are reported, the
// assertions only catch a broken switch.

const T0 = Date.now()
const LABEL = process.env.TIMING_LABEL || 'run'
const para = (i) => `Paragraph ${i}: the deploy script reads **config.yml**, checks the \`APP_ENV\` value and runs the migrations before swapping the colour. See [the notes](https://example.com/${i}).`
function itemsFor(id, n = 80) {
  const out = []
  for (let i = 0; i < n; i++) {
    out.push({ id: `${id}-u${i}`, threadId: id, runId: `${id}-r${i}`, pos: i * 3 + 1, type: 'user_message', status: 'completed', payload: { text: `Question ${i} about the deploy` }, updatedAt: T0 - (n - i) * 60_000 })
    out.push({ id: `${id}-c${i}`, threadId: id, runId: `${id}-r${i}`, pos: i * 3 + 2, type: 'command', status: 'completed', payload: { description: `ls deploy/${i}`, exitCode: 0 }, updatedAt: T0 - (n - i) * 60_000, startedAt: T0 - (n - i) * 60_000, completedAt: T0 - (n - i) * 60_000 + 900 })
    out.push({ id: `${id}-a${i}`, threadId: id, runId: `${id}-r${i}`, pos: i * 3 + 3, type: 'assistant_message', status: 'completed', payload: { text: `${para(i)}\n\n\`\`\`sh\nnpm run deploy -- --env=${i}\n\`\`\`\n\n${i === n - 1 ? `LAST-${id}` : para(i + 1)}` }, updatedAt: T0 - (n - i) * 60_000 + 1000 })
  }
  return out
}
const runsFor = (id, n = 80) => Array.from({ length: n }, (_, i) => ({ id: `${id}-r${i}`, status: 'completed', startedAt: T0 - (n - i) * 60_000, completedAt: T0 - (n - i) * 60_000 + 1000 }))
const ids = ['t_a', 't_b', 't_c']
const threads = () => ids.map((id, k) => ({ ...threadOf({ id, name: `Chat ${id.slice(2).toUpperCase()}`, machine: 'node:a', cwd: `/home/dev/projects/p${k}` }), machineName: 'devbox', updatedAt: T0 - k * 1000 }))

// Starts the clock, runs the action, and resolves with the ms until LAST-<id> is painted in the chat in front.
async function timed(page, id, action) {
  const waiter = page.evaluate(
    (id) =>
      new Promise((resolve) => {
        // From the moment the page is asked to open it (the click, after the
        // finger lifts or the button is released): what a person waits for.
        // A load started on the press or hover counts in the app's favour.
        let t0 = null
        document.addEventListener('click', () => (t0 ??= performance.now()), { capture: true, once: true })
        const tick = () => {
          if (t0 === null) return requestAnimationFrame(tick)
          const h = document.querySelector(`.chat-host[data-chat-tab-id="chat:${id}"][data-active="true"]`)
          if (h && h.getClientRects().length && getComputedStyle(h).visibility !== 'hidden' && h.textContent.includes(`LAST-${id}`)) {
            const ms = Math.round(performance.now() - t0)
            const sc = h.querySelector('.chat-scroll')
            // A jump: what is on screen moves after the feed is first shown.
            // Measured as the distance from the end (a feed pinned to its end
            // whose rows below grow does not move what is shown).
            const gap = () => (sc ? sc.scrollHeight - sc.scrollTop - sc.clientHeight : 0)
            const gap0 = gap()
            setTimeout(() => {
              window.__jumps = (window.__jumps || 0) + (Math.abs(gap() - gap0) > 4 ? 1 : 0)
              resolve(ms)
            }, 300)
          } else requestAnimationFrame(tick)
        }
        tick()
      }),
    id,
  )
  await page.waitForTimeout(20)
  await action()
  return waiter
}

async function setup(page) {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
  })
  const hub = await liveHub(page, { threads: threads(), snapshotDelay: 150, hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
  for (const id of ids) {
    hub.items.set(id, itemsFor(id))
    hub.runs.set(id, runsFor(id))
  }
  return hub
}

function save(name, results) {
  mkdirSync('test-results/switch-timing', { recursive: true })
  writeFileSync(`test-results/switch-timing/${LABEL}-${name}.json`, JSON.stringify(results, null, 1))
  console.log(`TIMING ${LABEL} ${name} ${JSON.stringify(results)}`)
}

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  test('phone: tap-to-content for first open, another chat, a return, from a terminal, and a cold launch', async ({ page }) => {
    test.setTimeout(120_000)
    await setup(page)
    await page.goto('/')
    await expect(page.locator('.ph-row', { hasText: 'Chat A' })).toBeVisible()
    const r = {}
    const back = () => page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap()
    // A person's tap: a 120 ms press (the load may start on the press).
    const cdp = await page.context().newCDPSession(page)
    const open = (name) => async () => {
      const b = await page.locator('.ph-row', { hasText: name }).boundingBox()
      const pt = [{ x: b.x + b.width / 2, y: b.y + b.height / 2, id: 1, radiusX: 3, radiusY: 3, force: 1 }]
      await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: pt })
      await page.waitForTimeout(120)
      await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
    }
    r.firstOpen = await timed(page, 't_a', open('Chat A'))
    await back()
    r.another = await timed(page, 't_b', open('Chat B'))
    await back()
    r.returnTo = await timed(page, 't_a', open('Chat A'))
    await back()
    // A terminal, then a chat seen before.
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-new-term').tap()
    await page.selectOption('#modal-host', 'devbox-1')
    await page.locator('[data-act="connect"]').tap()
    await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
    await page.locator('.side-back').tap()
    await page.getByRole('button', { name: 'Chats', exact: true }).tap()
    r.fromTerminal = await timed(page, 't_b', open('Chat B'))
    // A cold launch with Chat B the chat shown: from the navigation's start.
    await page.reload({ waitUntil: 'commit' })
    r.coldLaunch = await page.evaluate(
      (id) =>
        new Promise((resolve) => {
          const tick = () => {
            const h = document.querySelector(`.chat-host[data-chat-tab-id="chat:${id}"][data-active="true"]`)
            if (h && h.getClientRects().length && h.textContent.includes(`LAST-${id}`)) requestAnimationFrame(() => resolve(Math.round(performance.now())))
            else requestAnimationFrame(tick)
          }
          tick()
        }),
      't_b',
    )
    r.jumps = await page.evaluate(() => window.__jumps || 0)
    save('phone', r)
    for (const v of Object.values(r)) expect(v).toBeLessThan(10_000) // includes 300 ms of the jump watch
  })
})

test('desktop: tap-to-content switching chats in the sidebar', async ({ page }) => {
  test.setTimeout(120_000)
  await setup(page)
  await page.goto('/')
  // A person's click: the pointer rests on the row ~200 ms before the press.
  const open = (name) => async () => {
    await page.locator('#side .nav-card', { hasText: name }).hover()
    await page.waitForTimeout(200)
    await page.locator('#side .nav-card', { hasText: name }).click()
  }
  await expect(page.locator('#side .nav-card', { hasText: 'Chat A' })).toBeVisible()
  const r = {}
  r.firstOpen = await timed(page, 't_a', open('Chat A'))
  r.another = await timed(page, 't_b', open('Chat B'))
  r.returnTo = await timed(page, 't_a', open('Chat A'))
  r.third = await timed(page, 't_c', open('Chat C'))
  r.returnTo2 = await timed(page, 't_b', open('Chat B'))
  r.jumps = await page.evaluate(() => window.__jumps || 0)
  save('desktop', r)
  for (const v of Object.values(r)) expect(v).toBeLessThan(10_000) // includes 300 ms of the jump watch
})
