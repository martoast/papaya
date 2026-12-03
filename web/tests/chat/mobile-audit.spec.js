import { test, expect } from '@playwright/test'
import { mkdirSync, writeFileSync } from 'node:fs'
import { liveHub, threadOf, HELLO } from './live-hub.js'

// Evidence for docs/chat/progress/henry2-mobile-audit.md: every phone screen
// with chat on, at 390x844 and 360x780 (touch, mobile), and which elements of
// the old Papaya page are visible on each. Writes to AUDIT_DIR.

const DIR = process.env.AUDIT_DIR || 'test-results/mobile-audit'
mkdirSync(DIR, { recursive: true })
const T0 = Date.now()
const LONG = 'Please look through the deploy scripts in this folder and tell me which ones still point at the old server, then suggest the smallest change for each.'

const threads = () => [
  { ...threadOf({ id: 't_a', name: '', machine: 'node:a', status: 'waiting', cwd: '/home/dev/projects/harbor-api' }), title: 'Rate limit the search endpoint', machineName: 'devbox', pendingKind: 'approval', updatedAt: T0 - 60_000 },
  { ...threadOf({ id: 't_b', name: '', machine: 'node:a', status: 'running', cwd: '/home/dev/projects/harbor-api' }), title: 'Fix the flaky invoice test', machineName: 'devbox', activeRunStartedAt: T0 - 95_000, updatedAt: T0 - 120_000 },
  { ...threadOf({ id: 't_c', name: 'Release notes', machine: 'node:a', cwd: '/home/dev' }), machineName: 'devbox', updatedAt: T0 - 3 * 3_600_000 },
  { ...threadOf({ id: 't_d', name: '', machine: 'node:a', cwd: '/home/dev/projects/site' }), title: 'Move the blog to the new theme', machineName: 'devbox', settledAt: T0 - 86_400_000, updatedAt: T0 - 86_400_000 },
]
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Add a rate limit to the public search endpoint. 60 requests per minute per API key.' }, updatedAt: T0 - 90_000 },
  { id: 'r1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'file_read', status: 'completed', payload: { path: 'app/Http/Kernel.php' }, updatedAt: T0 - 80_000, startedAt: T0 - 85_000, completedAt: T0 - 84_000 },
  { id: 'a1', threadId: 't_a', runId: 'r_1', pos: 3, type: 'assistant_message', status: 'completed', payload: { text: 'Search has no limit today. I added a sliding window of 60 requests per minute per API key. The counters need a new table, so I have to run the migration.' }, updatedAt: T0 - 70_000 },
  { id: 'ap1', threadId: 't_a', runId: 'r_1', pos: 4, type: 'approval', status: 'waiting', payload: { requestId: 'q_1', kind: 'command', title: 'Run a command', detail: 'php artisan migrate', toolName: 'Bash', input: { command: 'php artisan migrate' }, options: [{ id: 'allow', label: 'Allow' }, { id: 'deny', label: 'Deny' }] }, updatedAt: T0 - 60_000 },
]
const request = { id: 'q_1', threadId: 't_a', runId: 'r_1', itemId: 'ap1', kind: 'command', status: 'pending', payload: { requestId: 'q_1', kind: 'command', title: 'Run a command', detail: 'php artisan migrate', toolName: 'Bash', input: { command: 'php artisan migrate' }, options: [{ id: 'allow', label: 'Allow' }, { id: 'deny', label: 'Deny' }] }, createdAt: T0 - 60_000 }

// The old page's chrome: what is on screen, and how much of it.
const OLD = ['#tabbar', '#ambient', '#toasts > *', '#empty-state', '#resumable', '#dock', '#keypad', '#mic', '#more', '#recording-pill', '#offline-banner', '#status-text', '#reconnect', '.side-back', '.lg-toast', '.lg-modal', '[data-modal]', '.nav-foot', '#side .nav-head', '.chat-banners > *']
function inventory(page) {
  return page.evaluate((sels) => {
    const out = {}
    for (const s of sels) {
      const vis = [...document.querySelectorAll(s)].filter((e) => {
        const r = e.getBoundingClientRect()
        const cs = getComputedStyle(e)
        return r.width > 0 && r.height > 0 && cs.visibility !== 'hidden' && cs.display !== 'none' && Number(cs.opacity) > 0.05 && r.bottom > 0 && r.top < innerHeight
      })
      if (vis.length) out[s] = vis.map((e) => { const r = e.getBoundingClientRect(); return `${Math.round(r.x)},${Math.round(r.y)} ${Math.round(r.width)}x${Math.round(r.height)} "${(e.innerText || '').replace(/\s+/g, ' ').trim().slice(0, 60)}"` })
    }
    out.title = document.title
    out.body = { view: document.body.dataset.view, main: document.body.dataset.main, nav: document.body.dataset.nav, backdrop: document.documentElement.dataset.backdrop ?? null, scrollW: document.scrollingElement.scrollWidth, clientW: document.scrollingElement.clientWidth }
    return out
  }, OLD)
}

// Evidence, not a check: runs only when AUDIT_DIR is set (it drove the old
// sidebar of 26089a1; the phone home replaced it).
test.skip(!process.env.AUDIT_DIR, 'evidence capture: set AUDIT_DIR')

for (const vp of [{ width: 390, height: 844 }, { width: 360, height: 780 }]) {
  test.describe(`${vp.width}x${vp.height}`, () => {
    test.use({ viewport: vp, hasTouch: true, isMobile: true, deviceScaleFactor: 2 })
    test(`audit ${vp.width}`, async ({ page, context }) => {
      test.setTimeout(240_000)
      const notes = {}
      const W = vp.width
      const snap = async (name) => {
        await page.waitForTimeout(400)
        await page.screenshot({ path: `${DIR}/${name}-${W}.png` })
        notes[name] = await inventory(page)
        writeFileSync(`${DIR}/inventory-${W}.json`, JSON.stringify(notes, null, 1))
      }
      await page.goto('/healthz')
      await page.evaluate(async () => {
        const sessions = await fetch('/api/sessions').then((r) => r.json())
        await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
        localStorage.clear()
      })
      // The owner's shipping configuration: no chat terminal, no delete.
      const { deleteThread, ...hello } = HELLO
      const hub = await liveHub(page, { linkedTerminal: false, hello, threads: threads(), hosts: [{ name: 'devbox', fqdn: '', user: 'dev', online: true, known: true }, { name: 'laptop', fqdn: '', user: 'dev', online: true, known: true }, { name: 'tablet', fqdn: '', user: '', online: true, known: true }] })
      hub.items.set('t_a', items)
      hub.requests.set('t_a', [request])
      hub.runs.set('t_a', [{ id: 'r_1', status: 'running', startedAt: T0 - 95_000 }])
      await page.goto('/')
      for (const ms of [150, 350, 700]) {
        await page.waitForTimeout(ms === 150 ? 150 : ms / 2)
        await page.screenshot({ path: `${DIR}/00-load-${ms}ms-${W}.png` })
      }
      await expect(page.locator('#side .nav-card').first()).toBeVisible()
      await page.waitForTimeout(1500)
      await snap('01-home')

      // The sidebar foot: Machines, Devices, Team, Themes.
      for (const [label, name] of [['Machines', '11-machines'], ['Devices', '12-devices'], ['Team', '13-team'], ['Themes', '14-themes']]) {
        const b = page.locator('#side .nav-foot').getByRole('button', { name: label })
        if (!(await b.count())) { notes[name] = 'not offered'; continue }
        await b.tap({ timeout: 5000 }).catch(() => (notes[name] = 'could not tap: something covers the foot'))
        await page.waitForTimeout(700)
        await snap(name)
        await page.keyboard.press('Escape')
        await page.waitForTimeout(300)
        for (let k = 0; k < 3; k++) {
          const x = page.getByRole('button', { name: /^(close|cancel|done|×|✕)$/i }).filter({ visible: true }).first()
          if (!(await x.count())) break
          await x.tap({ timeout: 3000 }).catch(() => {})
          await page.waitForTimeout(300)
        }
        notes[name + '-closed'] = await page.locator('#side .nav-foot').isVisible()
      }

      // A terminal in the shelf too (the restore panel lists sessions on the server).
      await page.locator('#side [data-shelf="terminals"]').getByRole('button', { name: 'New terminal' }).tap()
      await snap('02-new-terminal-dialog')
      await page.locator('[data-act="connect"]').tap()
      await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
      await page.waitForTimeout(1500)
      await page.keyboard.type("PS1='$ '; clear\n")
      await page.waitForTimeout(1200)
      await page.keyboard.type('ls\n')
      await page.waitForTimeout(800)
      await snap('03-terminal')
      await page.locator('.side-back').tap()
      await page.waitForTimeout(500)
      await snap('04-home-with-terminal')

      // A chat with an approval waiting.
      await page.locator('#side .nav-card', { hasText: 'Rate limit' }).tap()
      await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toBeVisible()
      await page.waitForTimeout(800)
      await snap('05-chat-approval')
      // The composer with a long draft, then with the keyboard up (the layout
      // viewport shrinks, as interactive-widget=resizes-content does on Android).
      const view = page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')
      await view.locator('[data-composer]').tap()
      await view.locator('[data-composer]').fill(LONG)
      await snap('06-composer-draft')
      await page.setViewportSize({ width: vp.width, height: vp.height - 300 })
      await page.waitForTimeout(600)
      await snap('07-composer-keyboard-up')
      await page.setViewportSize(vp)
      await view.locator('[data-composer]').fill('')
      await page.waitForTimeout(400)
      // The header's overflow menu.
      const more = view.getByRole('button', { name: 'More options' })
      if (await more.count()) {
        await more.tap()
        await snap('08-chat-header-menu')
        await page.keyboard.press('Escape')
        await page.locator('.chat-host[data-active="true"] .chat-header').tap({ position: { x: 200, y: 20 } }).catch(() => {})
      }
      // Back to the list; a row's menu and a swipe.
      await view.getByRole('button', { name: 'Back to chats' }).tap()
      await page.waitForTimeout(400)
      await page.getByRole('button', { name: 'More for Release notes' }).tap()
      await snap('09-row-menu')
      await page.locator('#side .nav-head').tap()
      // A working chat.
      await page.locator('#side [data-shelf="working"] .nav-shelf-head').tap()
      await snap('10-home-working-shelf')

      // New chat: several machines, one not set up.
      await page.locator('#side').getByRole('button', { name: 'New chat', exact: true }).tap()
      await page.waitForTimeout(800)
      await snap('15-new-chat')
      await page.keyboard.press('Escape')
      await page.waitForTimeout(300)

      // Reconnecting: the network goes, then the chat socket.
      await page.goto('/')
      await page.locator('#side .nav-card').first().waitFor({ state: 'attached' })
      await page.waitForTimeout(1000)
      // A reload shows the chat that was shown: on a phone, that chat's page.
      notes['reload-shows'] = await page.evaluate(() => [document.body.dataset.view, document.body.dataset.main])
      if (notes['reload-shows'][0] === 'main') {
        await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap().catch(() => {})
        await page.waitForTimeout(500)
      }
      await page.locator('#side .nav-card', { hasText: 'Release notes' }).tap()
      await page.waitForTimeout(600)
      await context.setOffline(true)
      for (const ws of hub.sockets) await ws.close().catch(() => {})
      await page.waitForTimeout(5000)
      await snap('16-offline-in-chat')
      await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap().catch(() => {})
      await page.waitForTimeout(800)
      await snap('17-offline-home')
      await context.setOffline(false)
      await page.waitForTimeout(4000)

      // Empty: no chats, no terminals.
      await page.goto('/healthz')
      await page.evaluate(async () => {
        const sessions = await fetch('/api/sessions').then((r) => r.json())
        await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
        localStorage.clear()
      })
      await page.unrouteAll({ behavior: 'ignoreErrors' })
      await liveHub(page, { threads: [] })
      await page.goto('/')
      await page.waitForTimeout(1500)
      await snap('18-empty')

      writeFileSync(`${DIR}/inventory-${W}.json`, JSON.stringify(notes, null, 1))
    })
  })
}
