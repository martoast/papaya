import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Home (home/HomeView.jsx; Alex, 2026-12-10): the page Papaya opens on. A
// request card on Home answers like its chat's own, but only the exact
// request Home shows and only while Home shows it (Sol on home-8e83be0 and
// home-d6c84a4): a pick followed by leaving Home before the auto-advance
// answers nothing; a request replaced under a Home row is not answerable
// from it; a chat the shell drops leaves Home at once; an unresolved
// message to the Conductor is never sent twice.

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a', status: 'waiting' }), machineName: 'devbox', pendingKind: 'question', updatedAt: T0 - 10_000 },
  { ...threadOf({ id: 't_b', name: 'Beta', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 20_000 },
  { ...threadOf({ id: 't_c', name: 'Conductor', machine: 'node:a' }), conductor: true, machineName: 'devbox', updatedAt: T0 - 30_000 },
]
const qPayload = (id) => ({ requestId: id, questions: [{ header: 'Export', question: 'Which columns should the export include?', options: [{ label: 'Same as the table' }, { label: 'Everything' }] }] })
const question = (id) => ({ id, threadId: 't_a', runId: 'r_1', itemId: `qi_${id}`, kind: 'question', status: 'pending', payload: qPayload(id), createdAt: T0 - 60_000 })
const items = (id) => [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Add a CSV export.' }, updatedAt: T0 - 90_000 },
  { id: `qi_${id}`, threadId: 't_a', runId: 'r_1', pos: 2, type: 'question', status: 'waiting', payload: qPayload(id), updatedAt: T0 - 60_000 },
]
const homeWith = (reqId) => ({
  at: T0,
  conductorId: 't_c',
  brief: { text: 'Alpha asks about the export; Beta is close.', at: T0 - 600_000, by: 'conductor' },
  needs: [{ id: `request:${reqId}`, kind: 'question', chatId: 't_a', chatName: 'Alpha', title: 'Alpha asks', context: 'Which columns?', options: [], at: T0 - 60_000 }],
  moving: [{ chatId: 't_b', name: 'Beta', state: 'working', goal: 'all tests green', at: T0 - 5_000 }],
  stuck: [],
  done: [{ kind: 'goal', title: 'Ship the theme', chatId: 't_b', chatName: 'Beta', at: T0 - 3_600_000 }],
})
const responses = (hub) => hub.commands.filter((c) => c.type === 'request.respond')
const home = (page) => page.locator('section.home').first()
const option = (page, label) => home(page).getByRole('button', { name: new RegExp(label) }).first()

async function start(page, { reqId = 'q_1', storeReq = 'q_1' } = {}) {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const hub = await liveHub(page, { threads: threads(), linkedTerminal: false, home: homeWith(reqId), hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
  hub.items.set('t_a', items(storeReq))
  hub.requests.set('t_a', [question(storeReq)])
  hub.runs.set('t_a', [{ id: 'r_1', status: 'running', startedAt: T0 - 95_000 }])
  await page.goto('/')
  return hub
}

test.describe('desktop', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('opens on Home: greeting, facts, the brief as the Conductor\'s, moving, done; a chat hides it and the Home row brings it back', async ({ page }) => {
    await start(page)
    await expect(home(page).locator('.home-greeting')).toBeVisible()
    await expect(home(page).locator('.home-facts')).toHaveText('1 thing needs you · 1 chat moving · 1 done today')
    await expect(home(page).locator('.home-brief-by')).toContainText('The Conductor')
    await expect(home(page).getByText('all tests green')).toBeVisible()
    await expect(home(page).getByText('Ship the theme')).toBeVisible()
    await page.locator('#side .nav-card', { hasText: 'Beta' }).click()
    await expect(page.locator('.home-host')).toBeHidden()
    await page.getByRole('button', { name: 'Home', exact: true }).click()
    await expect(page.locator('.home-host')).toBeVisible()
  })

  test('a question answered on its Home card is one answer for that exact request', async ({ page }) => {
    const hub = await start(page)
    await option(page, 'Same as the table').click()
    await expect.poll(() => responses(hub).length).toBe(1)
    expect(responses(hub)[0].requestId).toBe('q_1')
  })

  test('the pick, then a chat before the auto-advance: no answer', async ({ page }) => {
    const hub = await start(page)
    await expect(option(page, 'Same as the table')).toBeVisible()
    await page.evaluate(() => {
      ;[...document.querySelectorAll('section.home button')].find((b) => b.textContent.includes('Same as the table')).click()
      ;[...document.querySelectorAll('#side .nav-card')].find((c) => c.textContent.includes('Beta')).click()
    })
    await expect(page.locator('.home-host')).toBeHidden()
    await page.waitForTimeout(800)
    expect(responses(hub)).toHaveLength(0)
  })

  test('a request replaced under a Home row is not answerable from it', async ({ page }) => {
    // Home lists q_1; the chat's pending request is q_2 (replaced).
    const hub = await start(page, { reqId: 'q_1', storeReq: 'q_2' })
    await expect(home(page).getByText('Which columns?')).toBeVisible()
    await expect(home(page).locator('.chat-option')).toHaveCount(0)
    await page.waitForTimeout(400)
    expect(responses(hub)).toHaveLength(0)
  })

  test('a chat the shell drops leaves Home at once and stays gone: through a stale reload, and after hiding and reopening Home', async ({ page }) => {
    const hub = await start(page)
    await expect(home(page).getByText('Which columns should the export include?')).toBeVisible()
    hub.home = homeWith('q_1') // every reload still lists it (stale): the drop must hold anyway
    const before = hub.homeLoads
    hub.dropFromShell('t_a')
    await expect(home(page).getByText(/Which columns/)).toHaveCount(0, { timeout: 1500 })
    await expect.poll(() => hub.homeLoads).toBeGreaterThan(before) // the stale reload came back
    await page.waitForTimeout(300)
    await expect(home(page).getByText(/Which columns/)).toHaveCount(0)
    await page.locator('#side .nav-card', { hasText: 'Beta' }).click()
    await expect(page.locator('.home-host')).toBeHidden()
    await page.getByRole('button', { name: 'Home', exact: true }).click()
    await expect(page.locator('.home-host')).toBeVisible()
    await expect(home(page).getByText(/Which columns/)).toHaveCount(0)
  })

  test('a message to the Conductor whose outcome is unknown is not sent again, even from another Home', async ({ page }) => {
    const hub = await start(page)
    hub.silentSends.add('t_c')
    const box = home(page).getByRole('textbox', { name: 'Ask the Conductor' })
    await box.fill('What is Beta doing?')
    await box.press('Enter')
    // The real unknown state: no ack within the socket's timeout.
    await expect(home(page).locator('.home-ask-sent[data-state="unsure"]')).toBeVisible({ timeout: 20_000 })
    await expect(box).toBeDisabled()
    await expect(home(page).getByRole('button', { name: 'Send' })).toBeDisabled()
    // Another Home (the phone's, a new instance): still blocked.
    await page.setViewportSize({ width: 390, height: 844 })
    const phoneHome = page.locator('.ph-pane[data-pane="chats"] section.home')
    await expect(phoneHome).toBeVisible()
    await expect(phoneHome.locator('.home-ask-sent[data-state="unsure"]')).toBeVisible()
    const phoneBox = phoneHome.getByRole('textbox', { name: 'Ask the Conductor' })
    await expect(phoneBox).toBeDisabled()
    await phoneBox.press('Enter').catch(() => {})
    await page.waitForTimeout(300)
    expect(hub.commands.filter((c) => c.type === 'message.send' && c.threadId === 't_c')).toHaveLength(1)
  })
})

test.describe('desktop, the item before its ack', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('a message to the Conductor whose item arrives before its ack: Home says sent and clears the words', async ({ page }) => {
    const hub = await start(page)
    hub.itemBeforeAck.add('t_c')
    const box = home(page).getByRole('textbox', { name: 'Ask the Conductor' })
    await box.fill('What is Beta doing?')
    await box.press('Enter')
    await expect(home(page).locator('.home-ask-sent[data-state="sent"]')).toBeVisible()
    await expect(box).toHaveValue('')
    await expect(home(page).getByText('Not sent')).toHaveCount(0)
    expect(hub.commands.filter((c) => c.type === 'message.send' && c.threadId === 't_c')).toHaveLength(1)
  })
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('Home tops the phone\'s chats; a pick then another tab before the auto-advance answers nothing', async ({ page }) => {
    const hub = await start(page)
    await expect(page.locator('.ph-pane[data-pane="chats"] section.home')).toBeVisible()
    await expect(option(page, 'Same as the table')).toBeVisible()
    await page.evaluate(() => {
      ;[...document.querySelectorAll('section.home button')].find((b) => b.textContent.includes('Same as the table')).click()
      document.querySelector('.ph-tab[aria-label="Terminals"]').click()
    })
    await page.waitForTimeout(800)
    expect(responses(hub)).toHaveLength(0)
  })

  test('answered on the phone\'s Home card', async ({ page }) => {
    const hub = await start(page)
    await option(page, 'Same as the table').click()
    await expect.poll(() => responses(hub).length).toBe(1)
    expect(responses(hub)[0].requestId).toBe('q_1')
  })
})
