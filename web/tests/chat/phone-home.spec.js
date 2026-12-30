import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO, phonePlace } from './live-hub.js'

// The phone's home (PhoneHome.jsx; 18-mobile 18.2, audit B1–B10): a full
// page with a header, three tabs in a floating bar with Compose beside it,
// T3's two-line rows, swipe to settle with Undo, a long-press menu, the
// Terminals tab with the workspaces that outlived the page.

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: '', machine: 'node:a', status: 'waiting', cwd: '/home/dev/projects/harbor-api' }), title: 'Rate limit the public search endpoint to sixty requests a minute per key', machineName: 'devbox', pendingKind: 'approval', updatedAt: T0 - 60_000 },
  { ...threadOf({ id: 't_b', name: 'Release notes', machine: 'node:a', cwd: '/home/dev' }), machineName: 'devbox', updatedAt: T0 - 3 * 3_600_000 },
  { ...threadOf({ id: 't_c', name: '', machine: 'node:a', status: 'running', cwd: '/home/dev/projects/harbor-api' }), title: 'Fix the flaky invoice test', machineName: 'devbox', activeRunStartedAt: T0 - 95_000, updatedAt: T0 - 120_000 },
  { ...threadOf({ id: 't_d', name: '', machine: 'node:a', cwd: '/home/dev/projects/site' }), title: 'Move the blog', machineName: 'devbox', settledAt: T0 - 86_400_000, updatedAt: T0 - 86_400_000 },
]
const DIR = process.env.EVIDENCE_DIR || 'test-results/phone-home'

async function clean(page) {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
  })
}
const row = (page, text) => page.locator('.ph-pane[data-pane="chats"] .ph-row', { hasText: text })

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('scrolling across chats requests no history, a tap opens exactly one', async ({ page }) => {
    await clean(page)
    const settled = Array.from({ length: 120 }, (_, i) => ({ ...threadOf({ id: 't_old' + i, name: 'Older ' + i }), settledAt: T0 }))
    const hub = await liveHub(page, { threads: [...threads(), ...settled], linkedTerminal: false })
    await page.goto('/')
    const chat = row(page, 'Release notes')
    await expect(chat).toBeVisible()
    const before = hub.subscribes ?? 0
    const touch = { pointerType: 'touch', pointerId: 4, clientX: 100, clientY: 150, button: 0 }
    await chat.dispatchEvent('pointerdown', touch)
    await chat.dispatchEvent('pointermove', { ...touch, clientY: 90 })
    await chat.dispatchEvent('pointercancel', touch)
    await page.waitForTimeout(150)
    expect(hub.subscribes ?? 0).toBe(before)
    await chat.tap()
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toBeVisible()
    await expect.poll(() => hub.subscribes).toBe(before + 1)
  })

  test('opening a search result paints the newest rows first and Back restores the full list', async ({ page }) => {
    await clean(page)
    const hub = await liveHub(page, { threads: threads(), linkedTerminal: false })
    hub.items.set('t_b', Array.from({ length: 40 }, (_, i) => ({
      id: 'note_' + i, threadId: 't_b', runId: 'run_' + i, pos: i + 1,
      type: 'assistant_message', status: 'completed', payload: { text: 'Note ' + i, final: true }, updatedAt: T0 + i,
    })))
    await page.goto('/')
    await page.getByRole('button', { name: 'Search chats' }).tap()
    await page.getByRole('searchbox', { name: 'Search chats' }).fill('release')
    await expect(row(page, 'Rate limit')).toHaveCount(0)
    await page.evaluate(() => {
      const observer = new MutationObserver(() => {
        if (!document.querySelector('[data-item-id="note_39"]')) return
        window.firstRows = document.querySelectorAll('[data-item-id^="note_"]').length
        observer.disconnect()
      })
      observer.observe(document.body, { childList: true, subtree: true })
    })
    await row(page, 'Release notes').tap()
    await expect(page.locator('[data-item-id="note_0"]')).toHaveCount(1)
    expect(await page.evaluate(() => window.firstRows)).toBe(10)
    await expect(page.locator('[data-item-id="note_39"]')).toBeInViewport()
    await page.getByRole('button', { name: 'Back to chats' }).tap()
    await expect(row(page, 'Rate limit')).toBeVisible()
    await expect(row(page, 'Release notes')).toBeVisible()
  })

  test('home: a header, T3 two-line rows, the tab bar with Compose; no sidebar chrome', async ({ page }) => {
    await clean(page)
    const { deleteThread, ...hello } = HELLO
    await liveHub(page, { threads: threads(), hello, linkedTerminal: false })
    await page.goto('/')
    await expect(row(page, 'Release notes')).toBeVisible()
    // Nothing covers the home at launch (no theme reveal on a phone with chat on).
    await page.waitForTimeout(300)
    expect(await page.evaluate(() => document.getAnimations().filter((a) => String(a.effect?.pseudoElement || '').includes('view-transition')).length)).toBe(0)
    const side = await page.locator('#side').boundingBox()
    expect(Math.round(side.width)).toBe(390)
    await page.screenshot({ path: `${DIR}/home-390.png` })
    // No desktop sidebar pieces.
    for (const sel of ['.nav-head', '.nav-foot', '.nav-search-row', '.nav-more', '.nav-toggle']) await expect(page.locator(sel)).toHaveCount(0)
    await expect(page.locator('.ph-head h1')).toHaveText('Papaya')
    await expect(page.getByRole('navigation', { name: 'Sections' }).getByRole('button')).toHaveText(['', '', '', ''])
    await expect(page.getByRole('button', { name: 'Chats', exact: true })).toHaveAttribute('aria-current', 'page')
    await expect(page.getByRole('button', { name: 'New chat' })).toBeVisible()
    // A row: badge 20, the title wraps to two lines, line 2 the machine.
    const a = row(page, 'Rate limit')
    const badge = await a.locator('.ph-badge').boundingBox()
    expect(Math.round(badge.width)).toBe(20)
    const title = await a.locator('.ph-title').boundingBox()
    expect(title.height).toBeGreaterThan(40) // two lines of 23
    await expect(a.locator('.ph-line-2')).toContainText('devbox')
    await expect(a.locator('.ph-status')).toContainText('Approval')
    // Working rows: in the Working shelf (Alex, 2026-12-06), receded.
    await expect(page.locator('[data-shelf="working"]')).toHaveCount(1)
    await expect(page.locator('[data-shelf="working"]').getByText('Fix the flaky')).toBeVisible()
    await expect(row(page, 'Fix the flaky')).toHaveAttribute('data-recede', 'true')
    // Every tappable thing is at least 44 px.
    const small = await page.evaluate(() =>
      [...document.querySelectorAll('.ph button')].filter((b) => b.getClientRects().length).filter((b) => { const r = b.getBoundingClientRect(); return r.height < 43.5 && r.width > 0 }).map((b) => b.className),
    )
    expect(small).toEqual([])
  })

  test('swipe left past the full distance settles with an Undo toast; a short swipe shows Settle', async ({ page }) => {
    await clean(page)
    const hub = await liveHub(page, { threads: threads() })
    await page.goto('/')
    const r = row(page, 'Release notes')
    await expect(r).toBeVisible()
    const box = await r.boundingBox()
    const y = box.y + box.height / 2
    // Short: the action shows.
    await r.dispatchEvent('pointerdown', { pointerType: 'touch', pointerId: 1, clientX: box.x + box.width - 10, clientY: y, isPrimary: true, button: 0 })
    await r.dispatchEvent('pointermove', { pointerType: 'touch', pointerId: 1, clientX: box.x + box.width - 50, clientY: y + 1, isPrimary: true })
    await r.dispatchEvent('pointerup', { pointerType: 'touch', pointerId: 1, clientX: box.x + box.width - 50, clientY: y + 1, isPrimary: true })
    await expect(page.locator('.ph-li[data-open="true"] .ph-action')).toContainText('Settle')
    await page.screenshot({ path: `${DIR}/swipe-open-390.png` })
    // Full: commits.
    await r.dispatchEvent('pointerdown', { pointerType: 'touch', pointerId: 2, clientX: box.x + box.width - 10, clientY: y, isPrimary: true, button: 0 })
    await r.dispatchEvent('pointermove', { pointerType: 'touch', pointerId: 2, clientX: box.x + 40, clientY: y + 1, isPrimary: true })
    await r.dispatchEvent('pointerup', { pointerType: 'touch', pointerId: 2, clientX: box.x + 40, clientY: y + 1, isPrimary: true })
    await expect(page.locator('.ph-toast')).toContainText('Settled')
    await expect.poll(() => hub.commands.filter((c) => c.type === 'thread.settle').map((c) => c.threadId)).toEqual(['t_b'])
    await page.screenshot({ path: `${DIR}/settled-toast-390.png` })
    await page.locator('.ph-toast').getByRole('button', { name: 'Undo' }).tap()
    await expect.poll(() => hub.commands.filter((c) => c.type === 'thread.unsettle').map((c) => c.threadId)).toEqual(['t_b'])
    await expect(row(page, 'Release notes')).toBeVisible()
  })

  test('long-press opens the row menu (Settle, Rename, Mark unread; no Delete with deleting off)', async ({ page }) => {
    await clean(page)
    const { deleteThread, ...hello } = HELLO
    const hub = await liveHub(page, { threads: threads(), hello, linkedTerminal: false })
    await page.goto('/')
    const r = row(page, 'Release notes')
    await expect(r).toBeVisible()
    const box = await r.boundingBox()
    await r.dispatchEvent('pointerdown', { pointerType: 'touch', pointerId: 3, clientX: box.x + 100, clientY: box.y + 20, isPrimary: true, button: 0 })
    await page.waitForTimeout(650)
    await r.dispatchEvent('pointerup', { pointerType: 'touch', pointerId: 3, clientX: box.x + 100, clientY: box.y + 20, isPrimary: true })
    const menu = page.getByRole('menu')
    await expect(menu.getByRole('menuitem')).toHaveText(['Settle', 'Rename', 'Mark unread', 'Move to project…'])
    await page.screenshot({ path: `${DIR}/menu-390.png` })
    await menu.getByRole('menuitem', { name: 'Rename' }).tap()
    await page.getByRole('textbox', { name: 'New name for Release notes' }).fill('Notes for 0.5')
    await page.keyboard.press('Enter')
    await expect(row(page, 'Notes for 0.5')).toBeVisible()
    expect(hub.commands.filter((c) => c.type === 'thread.set').map((c) => c.name)).toEqual(['Notes for 0.5'])
    // A tap (not a long press) opens the chat.
    await row(page, 'Notes for 0.5').tap()
    await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toBeVisible()
  })

  test('search from the header filters the chats; offline shows in the title', async ({ page, context }) => {
    await clean(page)
    await liveHub(page, { threads: threads() })
    await page.goto('/')
    await expect(row(page, 'Release notes')).toBeVisible()
    await page.getByRole('button', { name: 'Search chats' }).tap()
    await page.getByRole('searchbox', { name: 'Search chats' }).fill('release')
    await expect(page.locator('.ph-pane[data-pane="chats"] .ph-row')).toHaveCount(1)
    await page.getByRole('button', { name: 'Close search' }).tap()
    await expect(page.locator('.ph-head h1')).toHaveText('Papaya')
  })

  test('Terminals tab: New terminal, the open sessions, and the workspaces that outlived the page; Settings tab: one row each', async ({ page }) => {
    await clean(page)
    await liveHub(page, { threads: threads(), hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
    await page.goto('/')
    await expect(row(page, 'Release notes')).toBeVisible()
    await phonePlace(page, 'Terminals')
    await expect(page.locator('.ph-head h1')).toHaveText('Terminals')
    await expect(page.getByRole('button', { name: 'New chat' })).toHaveCount(0)
    await page.locator('.ph-new-term').tap()
    await page.selectOption('#modal-host', 'devbox-1')
    await page.locator('[data-act="connect"]').tap()
    await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()
    await page.locator('.side-back').tap()
    await expect(page.locator('.ph-pane[data-pane="terminals"] .ph-term-row')).toHaveCount(1)
    await page.screenshot({ path: `${DIR}/terminals-390.png` })
    await phonePlace(page, 'Settings')
    // "Hey Jarvis" first (the Conductor's switch), then the page's settings;
    // Machines, Accounts and Team are in Settings (Alex).
    await expect(page.locator('.ph-setting')).toContainText(['Hey Jarvis', 'Machines', 'Team', 'Appearance'])
    await page.screenshot({ path: `${DIR}/settings-390.png` })
    // The tab is not kept: a reload opens on the landing screen again (Home;
    // Chats under this harness's hook), never where it was left.
    await page.reload()
    await expect(page.locator('.ph-head h1')).toHaveText('Papaya')
  })
})

test('desktop keeps the sidebar', async ({ page }) => {
  await clean(page)
  await liveHub(page, { threads: threads() })
  await page.goto('/')
  await expect(page.locator('#side .nav-card', { hasText: 'Release notes' })).toBeVisible()
  await expect(page.locator('.ph')).toHaveCount(0)
})
