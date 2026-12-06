import { test, expect } from '@playwright/test'
import { liveHub } from './live-hub.js'

// Native session import UI:
// - New chat -> "Continue an existing session" -> scan -> live-session guard -> stopTab import
// - Imported history divider + "Imported" tag on backfilled user messages
// - Phone (390px) touch targets >= 44px

const SCANNED = [
  {
    id: '11111111-2222-3333-4444-555555555555',
    agent: 'claude',
    cwd: '/home/alex/papaya',
    title: 'Fix login bug',
    firstUser: 'Check auth.go please',
    updatedAt: Date.now() - 5 * 60_000,
    live: true,
    livePid: 4242,
    tmuxSession: 'Neon',
    tmuxPane: '%7',
  },
  {
    id: 'codex-sess-aaaa',
    agent: 'codex',
    cwd: '/home/alex/app',
    title: 'Run the build',
    updatedAt: Date.now() - 30 * 60_000,
    live: false,
  },
]

const TWO_HOSTS = [
  { name: 'hp', fqdn: '', user: 'alex', online: true, known: true },
  { name: 'omarchy2', fqdn: '', user: 'alex', online: true, known: true },
]

test('New chat -> Continue an existing session -> live-session guard -> Stop agent & move to chat -> opens imported chat with history', async ({ page }) => {
  const hub = await liveHub(page, { hosts: TWO_HOSTS })
  const importCalls = []
  const importedThread = {
    id: 't_imp_1234',
    name: 'Neon',
    title: 'Fix login bug',
    machine: 'hp',
    machineName: 'hp',
    agent: 'claude',
    account: 'machine',
    status: 'idle',
    updatedAt: Date.now(),
  }

  await page.route('**/api/chat/sessions/scan**', async (route) => {
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ machine: 'hp', sessions: SCANNED }),
    })
  })
  await page.route('**/api/chat/sessions/import', async (route) => {
    const body = route.request().postDataJSON()
    importCalls.push(body)
    if (!body.stopTab) {
      return route.fulfill({
        status: 409,
        contentType: 'application/json',
        body: JSON.stringify({
          code: 'session_live',
          error: 'That session is still running in a terminal. Exit the agent there first, then import again.',
          livePid: 4242,
          tmuxSession: 'Neon',
          tmuxPane: '%7',
        }),
      })
    }
    hub.threads.push(importedThread)
    hub.items.set('t_imp_1234', [
      { id: 'imp:notice', pos: 1, type: 'notice', status: 'completed', payload: { level: 'info', cause: 'session_import', text: 'Imported claude session from hp · read-only history' } },
      { id: 'imp:1', pos: 2, type: 'user_message', status: 'completed', payload: { text: 'Check auth.go please', imported: true, sender: { kind: 'human', via: 'import' } } },
      { id: 'imp:2', pos: 3, type: 'assistant_message', status: 'completed', payload: { text: 'Found a nil deref in auth.go.', final: true, imported: true } },
    ])
    return route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ thread: importedThread, importedItems: 2, totalItems: 2, truncated: false, alreadyExisted: false }),
    })
  })

  await page.goto('/')
  await page.locator('#side .nav-new').click()
  const sheet = page.locator('[data-modal="new-chat"]')
  await expect(sheet).toBeVisible()
  await sheet.getByRole('button', { name: 'Continue an existing session' }).click()

  const panel = sheet.locator('[data-import-panel="true"]')
  await expect(panel).toBeVisible()
  await expect(panel.locator('.imp-row')).toHaveCount(2)
  await expect(panel).toContainText('Fix login bug')
  await expect(panel).toContainText('Live · Neon')

  // Pick the live Claude session: live-session guard warns before resuming.
  await panel.locator('.imp-row[data-session-id="11111111-2222-3333-4444-555555555555"]').click()
  await expect(panel.locator('.imp-guard')).toBeVisible()
  await expect(panel.locator('#imp-acct-select')).toHaveValue('')

  // Clicking "Stop agent & move to chat" sends stopTab:true and opens the imported chat.
  await panel.getByRole('button', { name: 'Stop agent & move to chat' }).click()
  await expect(sheet).toHaveCount(0)
  await expect(page.locator('.chat-import-divider')).toContainText('Imported claude session from hp')
  await expect(page.locator('.chat-import-pill')).toContainText('Imported')
  await expect(page.locator('.chat')).toContainText('Found a nil deref in auth.go.')
  expect(importCalls).toHaveLength(1)
  expect(importCalls[0].stopTab).toBe(true)
  expect(importCalls[0].account).toBe('')
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('at 390 px: Continue an existing session rows and controls are >= 44 px with no horizontal overflow', async ({ page }) => {
    await liveHub(page, { hosts: TWO_HOSTS })
    await page.route('**/api/chat/sessions/scan**', async (route) => {
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ machine: 'hp', sessions: SCANNED }) })
    })
    await page.goto('/')
    await page.locator('#side .ph-compose').tap()
    const sheet = page.locator('[data-modal="new-chat"]')
    const contBtn = sheet.getByRole('button', { name: 'Continue an existing session' })
    expect((await contBtn.boundingBox()).height).toBeGreaterThanOrEqual(43.5)
    await contBtn.tap()
    const row = sheet.locator('.imp-row').first()
    await expect(row).toBeVisible()
    expect((await row.boundingBox()).height).toBeGreaterThanOrEqual(43.5)
    expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
  })
})
