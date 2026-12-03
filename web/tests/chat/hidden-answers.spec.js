import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Sol (review of 54fc9b6, blocking 3): a hidden chat never answers. The final
// single-choice pick, then another chat before its 250 ms auto-advance: no
// answer, the pick kept for the return; Enter/Esc while another chat is in
// front; a pending approval while on the phone's home or in a terminal: zero
// responses from the chat not in front, and one explicit response after
// returning to it.

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a', status: 'waiting' }), machineName: 'devbox', updatedAt: T0 - 10_000 },
  { ...threadOf({ id: 't_b', name: 'Beta', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 20_000 },
]
const questionPayload = { requestId: 'q_1', questions: [{ header: 'Export', question: 'Which columns should the export include?', options: [{ label: 'Same as the table' }, { label: 'Everything' }] }] }
const questionItems = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Add a CSV export.' }, updatedAt: T0 - 90_000 },
  { id: 'qi1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'question', status: 'waiting', payload: questionPayload, updatedAt: T0 - 60_000 },
]
const question = { id: 'q_1', threadId: 't_a', runId: 'r_1', itemId: 'qi1', kind: 'question', status: 'pending', payload: questionPayload, createdAt: T0 - 60_000 }
const approvalPayload = { requestId: 'p_1', kind: 'command', title: 'Run a command', detail: 'php artisan migrate --force', options: [{ id: 'allow', label: 'Allow' }, { id: 'deny', label: 'Deny' }] }
const approvalItems = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Migrate the database.' }, updatedAt: T0 - 90_000 },
  { id: 'ap1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'approval', status: 'waiting', payload: approvalPayload, updatedAt: T0 - 60_000 },
]
const approval = { id: 'p_1', threadId: 't_a', runId: 'r_1', itemId: 'ap1', kind: 'command', status: 'pending', payload: approvalPayload, createdAt: T0 - 60_000 }

const responses = (hub) => hub.commands.filter((c) => c.type === 'request.respond')
const view = (page) => page.locator('.chat-host[data-active="true"]')

async function hubWith(page, items, request) {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const hub = await liveHub(page, { threads: threads(), linkedTerminal: false, hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
  hub.items.set('t_a', items)
  hub.requests.set('t_a', [request])
  hub.runs.set('t_a', [{ id: 'r_1', status: 'running', startedAt: T0 - 95_000 }])
  return hub
}

test.describe('desktop', () => {
  test.use({ viewport: { width: 1280, height: 820 } })

  test('the final pick, then another chat before the auto-advance: no answer; back in the chat, the pick waits for one explicit answer', async ({ page }) => {
    const hub = await hubWith(page, questionItems, question)
    await page.goto('/')
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    const option = view(page).getByRole('button', { name: /Same as the table/ }).first()
    await expect(option).toBeVisible()
    // The pick and the switch in the same moment: well inside the 250 ms.
    await page.evaluate(() => {
      const host = document.querySelector('.chat-host[data-active="true"]')
      ;[...host.querySelectorAll('button')].find((b) => b.textContent.includes('Same as the table')).click()
      ;[...document.querySelectorAll('#side .nav-card')].find((c) => c.textContent.includes('Beta')).click()
    })
    await expect(view(page).locator('.chat-header')).toContainText('Beta')
    await page.waitForTimeout(800)
    expect(responses(hub)).toHaveLength(0)
    // Hidden chats are inert: nothing in them can take focus.
    expect(await page.evaluate(() => [...document.querySelectorAll('.chat-host[data-active="false"]')].every((h) => h.inert))).toBe(true)
    // Back: the choice is still picked, nothing sent until an explicit answer.
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    await expect(view(page).locator('.chat-header')).toContainText('Alpha')
    await page.waitForTimeout(600)
    expect(responses(hub)).toHaveLength(0)
    await expect(view(page).getByRole('button', { name: /Same as the table/ }).first()).toHaveAttribute('aria-pressed', 'true')
    await view(page).locator('.chat-input').focus()
    await page.keyboard.press('Enter')
    await expect.poll(() => responses(hub).length).toBe(1)
    expect(responses(hub)[0]).toMatchObject({ requestId: 'q_1', answers: { 'Which columns should the export include?': 'Same as the table' } })
  })

  test('Enter and Esc while another chat is in front answer nothing for the hidden approval', async ({ page }) => {
    const hub = await hubWith(page, approvalItems, approval)
    await page.goto('/')
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    await expect(view(page).getByRole('button', { name: /Allow/ }).first()).toBeVisible()
    await page.locator('#side .nav-card', { hasText: 'Beta' }).click()
    await expect(view(page).locator('.chat-header')).toContainText('Beta')
    await view(page).locator('.chat-input').focus()
    for (const key of ['Enter', 'Escape', 'Enter']) await page.keyboard.press(key)
    await page.locator('body').click({ position: { x: 900, y: 400 } })
    for (const key of ['Enter', 'Escape']) await page.keyboard.press(key)
    await page.waitForTimeout(500)
    expect(responses(hub)).toHaveLength(0)
    // Back in it: one explicit answer.
    await page.locator('#side .nav-card', { hasText: 'Alpha' }).click()
    await view(page).getByRole('button', { name: /^Allow/ }).first().click()
    await expect.poll(() => responses(hub).length).toBe(1)
    expect(responses(hub)[0]).toMatchObject({ requestId: 'p_1', decision: 'allow' })
  })
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('a pending approval while on the home or in a terminal: zero responses; one after returning', async ({ page }) => {
    const hub = await hubWith(page, approvalItems, approval)
    await page.goto('/')
    await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
    await expect(view(page).getByRole('button', { name: /Allow/ }).first()).toBeVisible()
    // On the home (the chat still the active tab, under it).
    await view(page).getByRole('button', { name: 'Back to chats' }).tap()
    for (const key of ['Enter', 'Escape', 'Enter']) await page.keyboard.press(key)
    // The page under the home: hidden, so nothing in it can be focused or hit.
    expect(await page.evaluate(() => document.activeElement?.closest?.('.chat-host') ?? null)).toBe(null)
    // In a terminal.
    await page.getByRole('button', { name: 'Terminals', exact: true }).tap()
    await page.locator('.ph-new-term').tap()
    await page.selectOption('#modal-host', 'devbox-1')
    await page.locator('[data-act="connect"]').tap()
    await page.locator('.term-host[data-active="true"]').waitFor()
    for (const key of ['Enter', 'Escape']) await page.keyboard.press(key)
    await page.waitForTimeout(500)
    expect(responses(hub)).toHaveLength(0)
    // Back to the chat: one explicit answer.
    await page.locator('.side-back').tap()
    await page.getByRole('button', { name: 'Chats', exact: true }).tap()
    await page.locator('.ph-row', { hasText: 'Alpha' }).tap()
    await view(page).getByRole('button', { name: /^Allow/ }).first().tap()
    await expect.poll(() => responses(hub).length).toBe(1)
    expect(responses(hub)[0]).toMatchObject({ requestId: 'p_1', decision: 'allow' })
    await page.evaluate(async () => {
      const sessions = await fetch('/api/sessions').then((r) => r.json())
      await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    })
  })
})
