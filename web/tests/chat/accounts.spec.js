import { test, expect } from '@playwright/test'
import { accountsHub, openAccountsFromMenu, openMenu, account, NOTE, SIGN_IN_URL, ADDRESS } from './accounts-hub.js'

// Settings > Accounts (src/chat/accounts): grouped by provider (Claude,
// ChatGPT, Gemini), inline rename, Claude setup-token paste, ChatGPT sign-in,
// no per-machine switches.

const PAGE = '/?chat-fixture=10-requests&chat-realtime=0'
const CLAUDE_TOKEN = 'sk-ant-oat01-CLAUDE-SECRET-TOKEN-1234567890'
const SECRETS = ['CODE-SECRET', 'STATE-SECRET', 'ATTEMPT-SECRET', 'CLAUDE-SECRET', 'auth.openai.com', '127.0.0.1:1455']

function watch(page) {
  const said = []
  page.on('console', (m) => said.push(m.text()))
  page.on('pageerror', (e) => said.push(String(e?.stack ?? e)))
  return {
    async leaks() {
      const kept = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, location.href, document.cookie, history.state]))
      const all = `${kept}\n${said.join('\n')}`
      return SECRETS.filter((s) => all.includes(s))
    },
  }
}

const THREE = [
  account({ id: 'acc-c1', driver: 'claude', kind: 'api_key', label: 'Claude 1', identity: '', plan: '', usedAt: Date.now() - 2 * 60_000 }),
  account({ id: 'acc1', driver: 'codex', label: 'Work', identity: 'a…@example.com', plan: 'Plus', usedAt: Date.now() - 5 * 60_000 - 5000 }),
  account({ id: 'acc2', driver: 'codex', label: 'Personal', state: 'needs_sign_in' }),
]

test('a hub that holds no accounts (404 accounts_off): the menu has no Accounts at all', async ({ page }) => {
  const hub = await accountsHub(page, { listAnswer: { status: 404, body: { error: 'this Papaya does not hold provider accounts', code: 'accounts_off' } } })
  await page.goto(PAGE)
  await expect.poll(() => hub.calls.length).toBeGreaterThan(0)
  await openMenu(page)
  await expect(page.locator('#settings')).toBeVisible()
  await expect(page.locator('#accounts-item')).toBeHidden()
  expect(hub.calls.length).toBeGreaterThan(0)
  expect(hub.calls.every((c) => c[0] === 'GET' && c[1] === '/api/chat/accounts')).toBe(true)
})

test('not the owner (403): no Accounts either', async ({ page }) => {
  await accountsHub(page, { listAnswer: { status: 403, body: { error: 'forbidden', code: 'forbidden' } } })
  await page.goto(PAGE)
  await openMenu(page)
  await expect(page.locator('#settings')).toBeVisible()
  await expect(page.locator('#accounts-item')).toBeHidden()
})

test('grouped by provider (Claude, ChatGPT, Gemini), no machine switches, empty state per provider', async ({ page }) => {
  await accountsHub(page, { accounts: THREE, signIn: false })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  await expect(panel).toContainText('Sign in once here. Every machine on your Papaya network uses these accounts.')
  await expect(panel.locator('.acct-group')).toHaveCount(3)
  await expect(panel.locator('.acct-group-title')).toHaveText(['Claude', 'ChatGPT', 'Gemini'])
  // No machine switches anywhere in the page.
  await expect(panel.getByRole('switch')).toHaveCount(0)
  await expect(panel.locator('.acct-machines')).toHaveCount(0)

  const work = panel.locator('.acct-row[data-account="acc1"]')
  await expect(work.locator('.acct-name-btn')).toHaveText('Work')
  await expect(work.locator('.acct-status-ok')).toHaveText('OK')
  await expect(work.locator('.dev-row-meta')).toHaveText('a…@example.com · Plus · last used 5 min ago')

  const personal = panel.locator('.acct-row[data-account="acc2"]')
  await expect(personal.locator('.acct-badge')).toHaveText('Needs sign-in')

  const gemini = panel.locator('.acct-group[data-provider-group="gemini"]')
  await expect(gemini).toContainText('No Gemini account yet')

  await page.keyboard.press('Escape')
  await expect(panel).toHaveCount(0)
})

test('add a Claude account by pasting setup-token: shape checked, password input, never leaked', async ({ page }) => {
  const seen = watch(page)
  const hub = await accountsHub(page)
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  await expect(panel.locator('.acct-group[data-provider-group="claude"]')).toContainText('No Claude account yet')
  await panel.getByRole('button', { name: 'Add account' }).click()
  await panel.locator('.acct-provider-pick').getByRole('button', { name: 'Claude' }).click()
  const label = panel.locator('#acct-claude-label')
  await expect(label).toBeFocused()
  await expect(label).toHaveValue('Claude 1')
  const tok = panel.locator('#acct-claude-token')
  await expect(tok).toHaveAttribute('type', 'password')
  await expect(tok).toHaveAttribute('autocomplete', 'off')
  // Bad shape is rejected before sending.
  await tok.fill('not-a-valid-token')
  await panel.getByRole('button', { name: 'Save' }).click()
  await expect(panel.locator('.acct-add .dev-error')).toContainText('sk-ant-oat01-')
  expect(hub.calls.filter((c) => c[1] === '/api/chat/accounts/token')).toEqual([])

  await tok.fill(CLAUDE_TOKEN)
  await panel.getByRole('button', { name: 'Save' }).click()
  await expect(panel.locator('.acct-group[data-provider-group="claude"] .acct-row')).toHaveCount(1)
  await expect(panel.locator('.acct-group[data-provider-group="claude"] .acct-name-btn')).toHaveText('Claude 1')
  await expect(panel.locator('#acct-claude-token')).toHaveCount(0)
  expect(hub.calls.filter((c) => c[1] === '/api/chat/accounts/token')).toEqual([
    ['POST', '/api/chat/accounts/token', { driver: 'claude', label: 'Claude 1', token: CLAUDE_TOKEN }],
  ])
  expect(await seen.leaks()).toEqual([])
})

test('inline rename via tap on label sends PATCH and updates the row', async ({ page }) => {
  const hub = await accountsHub(page, { accounts: THREE })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  const row = panel.locator('.acct-row[data-account="acc-c1"]')
  await row.locator('.acct-name-btn').click()
  const input = row.getByRole('textbox', { name: 'Account name' })
  await expect(input).toBeFocused()
  await input.fill('Claude Personal')
  await row.getByRole('button', { name: 'Save' }).click()
  await expect(row.locator('.acct-name-btn')).toHaveText('Claude Personal')
  expect(hub.calls.filter((c) => c[0] === 'PATCH')).toEqual([['PATCH', '/api/chat/accounts/acc-c1', { label: 'Claude Personal' }]])
})

test('add a ChatGPT account: Add account -> ChatGPT -> sign-in link -> pasted address; nothing leaked', async ({ page }) => {
  const seen = watch(page)
  const hub = await accountsHub(page)
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  await panel.getByRole('button', { name: 'Add account' }).click()
  await panel.locator('.acct-provider-pick').getByRole('button', { name: 'ChatGPT' }).click()
  const name = panel.getByRole('textbox', { name: 'Name of the account' })
  await expect(name).toBeFocused()
  await expect(name).toHaveValue('ChatGPT')
  await name.fill('Work')
  await name.press('Enter')
  const link = panel.getByRole('link', { name: 'Open ChatGPT sign-in' })
  await expect(link).toHaveAttribute('href', SIGN_IN_URL)
  const field = panel.locator('#acct-address-input')
  await field.fill(`  ${ADDRESS}\n`)
  await panel.getByRole('button', { name: 'Finish' }).click()
  const row = panel.locator('.acct-row', { hasText: 'Work' })
  await expect(row.locator('.dev-row-meta')).toHaveText('o…@example.com · Plus')
  await expect(panel.locator('.acct-add')).toHaveCount(0)
  expect(hub.calls.filter((c) => c[0] === 'POST')).toEqual([
    ['POST', '/api/chat/accounts/signin', { driver: 'codex', label: 'Work' }],
    ['POST', '/api/chat/accounts/signin/ATTEMPT-SECRET-1', { address: ADDRESS }],
  ])
  expect(await seen.leaks()).toEqual([])
})

test('remove asks once, then removes and shows the note; refusal shows Confirm it is you', async ({ page }) => {
  const words = 'this needs a person on an enrolled device with an active session: confirm it is you there first'
  const hub = await accountsHub(page, {
    accounts: THREE,
    stopping: 1,
    changeAnswer: { status: 403, body: { error: words, code: 'needs_session' } },
  })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  const row = panel.locator('.acct-row[data-account="acc1"]')
  await row.getByRole('button', { name: 'Remove Work' }).click()
  await expect(row).toContainText('Remove Work? Chats using it are stopped on every machine.')
  await row.getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(row.locator('.dev-error')).toHaveText(words)
  const minted = page.waitForRequest((r) => r.url().endsWith('/api/chat/session') && r.method() === 'POST')
  await row.getByRole('button', { name: 'Confirm it is you' }).click()
  await minted

  hub.changeAnswer = null
  await row.getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(row).toHaveCount(0)
  await expect(panel.locator('.acct-notice')).toHaveText(`Stopping 1 chat. ${NOTE}`)
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  const atRest = (page) => page.waitForFunction(() => document.getAnimations().every((a) => a.playState !== 'running' || a.effect?.getTiming?.().iterations === Infinity))
  const small = (page) =>
    page.evaluate(() =>
      [...document.querySelectorAll('[data-modal="accounts"] :is(button, input, a)')]
        .map((el) => [el.className + ' ' + el.textContent.trim().slice(0, 20), el.getBoundingClientRect()])
        .filter(([, r]) => r.width && (r.width < 43.5 || r.height < 43.5))
        .map(([w, r]) => `${w} ${Math.round(r.width)}x${Math.round(r.height)}`),
    )
  const fits = (page) =>
    page.evaluate(() => {
      const sheet = document.querySelector('[data-modal="accounts"] .dev-sheet').getBoundingClientRect()
      return document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth && sheet.left >= 0 && sheet.right <= window.innerWidth && sheet.bottom <= window.innerHeight
    })

  test('at 390 px: grouped list and Claude token form fit, and every control is at least 44 px', async ({ page }) => {
    await accountsHub(page, { accounts: THREE })
    await page.goto(PAGE)
    const panel = await openAccountsFromMenu(page)
    await atRest(page)
    expect(await small(page)).toEqual([])
    expect(await fits(page)).toBe(true)
    await panel.getByRole('button', { name: 'Add account' }).tap()
    expect(await small(page)).toEqual([])
    await panel.locator('.acct-provider-pick').getByRole('button', { name: 'Claude' }).tap()
    expect(await small(page)).toEqual([])
    expect(await fits(page)).toBe(true)
    expect(await panel.locator('#acct-claude-token').evaluate((el) => parseFloat(getComputedStyle(el).fontSize))).toBeGreaterThanOrEqual(16)
  })
})
