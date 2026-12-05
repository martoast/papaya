import { test, expect } from '@playwright/test'
import { accountsHub, openAccountsFromMenu, openMenu, account, NOTE, SIGN_IN_URL, ADDRESS } from './accounts-hub.js'

// Settings > Accounts (src/chat/accounts): the hub's provider sign-ins, with
// every /api route answered by the spec (accounts-hub.js). No Go server is
// needed: a test build (vite build --mode chat-test, for the fixture page)
// behind any static server will do.

const PAGE = '/?chat-fixture=10-requests&chat-realtime=0'
const SECRETS = ['CODE-SECRET', 'STATE-SECRET', 'ATTEMPT-SECRET', 'auth.openai.com', '127.0.0.1:1455']

// What the page said and kept, to read for anything it must never hold.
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

const TWO = [
  account({ id: 'acc1', label: 'Work', identity: 'a…@example.com', plan: 'Plus', machines: ['hp'], usedAt: Date.now() - 5 * 60_000 - 5000 }),
  account({ id: 'acc2', label: 'Personal', state: 'needs_sign_in' }),
]

test('a hub that holds no accounts (404 accounts_off): the menu has no Accounts at all', async ({ page }) => {
  const hub = await accountsHub(page, { listAnswer: { status: 404, body: { error: 'this Papaya does not hold provider accounts', code: 'accounts_off' } } })
  await page.goto(PAGE)
  await expect.poll(() => hub.calls.length).toBeGreaterThan(0)
  await openMenu(page)
  // The owner's other chat setting is there, so the menu was decided.
  await expect(page.locator('#devices-item')).toBeVisible()
  await expect(page.locator('#accounts-item')).toBeHidden()
  expect(hub.calls).toEqual([['GET', '/api/chat/accounts', null]])
})

test('not the owner (403): no Accounts either', async ({ page }) => {
  await accountsHub(page, { listAnswer: { status: 403, body: { error: 'forbidden', code: 'forbidden' } } })
  await page.goto(PAGE)
  await openMenu(page)
  await expect(page.locator('#devices-item')).toBeVisible()
  await expect(page.locator('#accounts-item')).toBeHidden()
})

test('the list: name, provider, identity, plan, last used, a badge only when not ok, one switch per chat machine', async ({ page }) => {
  await accountsHub(page, { accounts: TWO, signIn: false })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  await expect(panel).toContainText('Sign in once here; every machine you allow uses it through Papaya.')
  const work = panel.locator('.acct-row[data-account="acc1"]')
  await expect(work.locator('.dev-row-name')).toHaveText('Work')
  await expect(work.locator('.dev-row-meta')).toHaveText('Codex · ChatGPT · a…@example.com · Plus · last used 5 min ago')
  await expect(work.locator('.acct-badge')).toHaveCount(0)
  // Only the machines chat is allowed on: hp and omarchy2, not mini.
  await expect(work.getByRole('switch')).toHaveText(['hp', 'omarchy2'])
  await expect(work.getByRole('switch', { name: 'hp' })).toHaveAttribute('aria-checked', 'true')
  await expect(work.getByRole('switch', { name: 'omarchy2' })).toHaveAttribute('aria-checked', 'false')
  await expect(work).not.toContainText('Not allowed on any machine yet')
  const personal = panel.locator('.acct-row[data-account="acc2"]')
  await expect(personal.locator('.acct-badge')).toHaveText('Needs sign-in')
  await expect(personal.locator('.dev-row-meta')).toHaveText('Codex · ChatGPT')
  await expect(personal).toContainText('Not allowed on any machine yet.')
  // A hub that cannot run the sign-in offers none.
  await expect(panel.getByRole('button', { name: 'Add account' })).toHaveCount(0)
  // Esc closes.
  await page.keyboard.press('Escape')
  await expect(panel).toHaveCount(0)
})

test('add an account: a name, the sign-in link, the pasted address, then the new row; nothing of it is kept', async ({ page }) => {
  const seen = watch(page)
  const hub = await accountsHub(page)
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  await expect(panel).toContainText('No account yet.')
  await panel.getByRole('button', { name: 'Add account' }).click()
  const name = panel.getByRole('textbox', { name: 'Name of the account' })
  await expect(name).toBeFocused()
  await expect(name).toHaveValue('ChatGPT')
  await name.fill('Work')
  await name.press('Enter')
  const link = panel.getByRole('link', { name: 'Open ChatGPT sign-in' })
  await expect(link).toHaveAttribute('href', SIGN_IN_URL)
  await expect(link).toHaveAttribute('target', '_blank')
  await expect(link).toHaveAttribute('rel', 'noopener noreferrer')
  await expect(panel).toContainText(
    'Sign in. Your browser will then try to open an address starting with http://127.0.0.1 and show an error page. That is expected. Copy that whole address from the address bar and paste it here.',
  )
  const field = panel.locator('#acct-address-input')
  await expect(field).toBeFocused()
  await expect(field).toHaveAttribute('autocomplete', 'off')
  await expect(field).toHaveAttribute('spellcheck', 'false')
  await expect(field).toHaveAttribute('autocapitalize', 'off')
  // The countdown is there, and no live region reads it out every second.
  await expect(panel.locator('.acct-time')).toHaveText(/^(10:00|9:5\d)$/)
  expect(await panel.locator('.acct-countdown').evaluate((el) => !!el.closest('[aria-live], [role="status"], [role="alert"], [role="timer"]'))).toBe(false)
  // An address that cannot be it is not sent: a try would spend the sign-in.
  await field.fill('https://chatgpt.com/')
  await panel.getByRole('button', { name: 'Finish' }).click()
  await expect(panel.locator('.acct-add .dev-error')).toContainText('the address starts with http://127.0.0.1')
  expect(hub.calls.filter((c) => c[1].includes('/signin/'))).toEqual([])
  await field.fill(`  ${ADDRESS}\n`)
  await panel.getByRole('button', { name: 'Finish' }).click()
  const row = panel.locator('.acct-row', { hasText: 'Work' })
  await expect(row.locator('.dev-row-meta')).toHaveText('Codex · ChatGPT · o…@example.com · Plus')
  await expect(row).toContainText('Not allowed on any machine yet.')
  await expect(row.getByRole('switch')).toHaveText(['hp', 'omarchy2'])
  for (const s of await row.getByRole('switch').all()) await expect(s).toHaveAttribute('aria-checked', 'false')
  // The form closed; the address is in no field.
  await expect(panel.locator('.acct-add')).toHaveCount(0)
  await expect(panel.locator('#acct-address-input')).toHaveCount(0)
  await expect(panel.getByRole('button', { name: 'Add account' })).toBeVisible()
  expect(hub.calls.filter((c) => c[0] === 'POST')).toEqual([
    ['POST', '/api/chat/accounts/signin', { driver: 'codex', label: 'Work' }],
    ['POST', '/api/chat/accounts/signin/ATTEMPT-SECRET-1', { address: ADDRESS }],
  ])
  expect(await seen.leaks()).toEqual([])
})

test('a sign-in that runs out says so, cannot be finished, and starts again', async ({ page }) => {
  const seen = watch(page)
  const hub = await accountsHub(page, { ttl: 2500 })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  await panel.getByRole('button', { name: 'Add account' }).click()
  await panel.getByRole('button', { name: 'Continue' }).click()
  await panel.locator('#acct-address-input').fill(ADDRESS)
  await expect(panel.locator('.acct-add[data-step="expired"]')).toContainText('That sign-in expired before it was finished. Nothing was added.')
  await expect(panel.locator('#acct-address-input')).toHaveCount(0)
  await expect(panel.getByRole('button', { name: 'Finish' })).toHaveCount(0)
  await expect(panel.getByRole('link', { name: 'Open ChatGPT sign-in' })).toHaveCount(0)
  expect(hub.calls.filter((c) => c[1].includes('/signin/'))).toEqual([])
  await panel.getByRole('button', { name: 'Start again' }).click()
  await expect(panel.getByRole('textbox', { name: 'Name of the account' })).toBeFocused()
  await panel.getByRole('button', { name: 'Continue' }).click()
  await expect(panel.getByRole('link', { name: 'Open ChatGPT sign-in' })).toBeVisible()
  // A second attempt, and an empty field.
  await expect(panel.locator('#acct-address-input')).toHaveValue('')
  expect(hub.calls.filter((c) => c[1].endsWith('/signin')).length).toBe(2)
  expect(await seen.leaks()).toEqual([])
})

test('a finish the hub refuses (sign_in_failed): its words, the attempt is never sent twice, Start again works', async ({ page }) => {
  const seen = watch(page)
  const hub = await accountsHub(page, { finishAnswers: [{ status: 400, body: { error: 'the sign-in was declined at the provider', code: 'sign_in_failed' } }] })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  await panel.getByRole('button', { name: 'Add account' }).click()
  await panel.getByRole('button', { name: 'Continue' }).click()
  await panel.locator('#acct-address-input').fill(ADDRESS)
  // Twice at once: one request.
  await panel.locator('#acct-address-input').press('Enter')
  await panel.locator('#acct-address-input').press('Enter').catch(() => {})
  const failed = panel.locator('.acct-add[data-step="failed"]')
  await expect(failed.locator('.dev-error')).toHaveText('the sign-in was declined at the provider')
  await expect(panel.locator('#acct-address-input')).toHaveCount(0)
  await expect(panel.getByRole('button', { name: 'Finish' })).toHaveCount(0)
  expect(hub.calls.filter((c) => c[1].includes('/signin/')).map((c) => c[1])).toEqual(['/api/chat/accounts/signin/ATTEMPT-SECRET-1'])
  await failed.getByRole('button', { name: 'Start again' }).click()
  await panel.getByRole('button', { name: 'Continue' }).click()
  await expect(panel.locator('#acct-address-input')).toHaveValue('')
  await panel.locator('#acct-address-input').fill(ADDRESS)
  await panel.getByRole('button', { name: 'Finish' }).click()
  await expect(panel.locator('.acct-row', { hasText: 'ChatGPT' })).toContainText('Not allowed on any machine yet.')
  // A new attempt each time.
  expect(hub.calls.filter((c) => c[1].includes('/signin/')).map((c) => c[1])).toEqual(['/api/chat/accounts/signin/ATTEMPT-SECRET-1', '/api/chat/accounts/signin/ATTEMPT-SECRET-2'])
  expect(await seen.leaks()).toEqual([])
})

test('allow a machine, then take it away: what is being stopped and the hub note, once', async ({ page }) => {
  const hub = await accountsHub(page, { accounts: [account({ label: 'Work' })], stopping: 2 })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  const row = panel.locator('.acct-row[data-account="acc1"]')
  const sw = row.getByRole('switch', { name: 'omarchy2' })
  await expect(row).toContainText('Not allowed on any machine yet.')
  // By keyboard.
  await sw.focus()
  await page.keyboard.press('Enter')
  await expect(sw).toHaveAttribute('aria-checked', 'true')
  await expect(row).not.toContainText('Not allowed on any machine yet')
  // A grant says nothing more.
  await expect(panel.locator('.acct-notice')).toHaveCount(0)
  await sw.click()
  await expect(sw).toHaveAttribute('aria-checked', 'false')
  await expect(panel.locator('.acct-notice')).toHaveText(`Stopping 2 chats on omarchy2. ${NOTE}`)
  await expect(panel.locator('.acct-notice')).toHaveCount(1)
  expect(await panel.evaluate((el, note) => el.textContent.split(note).length - 1, NOTE)).toBe(1)
  await expect(row).toContainText('Not allowed on any machine yet.')
  expect(hub.calls.filter((c) => c[0] !== 'GET')).toEqual([
    ['PUT', '/api/chat/accounts/acc1/machines/omarchy2', null],
    ['DELETE', '/api/chat/accounts/acc1/machines/omarchy2', null],
  ])
  // Nothing being stopped: only the note.
  hub.stopping = 0
  await row.getByRole('switch', { name: 'hp' }).click()
  await expect(row.getByRole('switch', { name: 'hp' })).toHaveAttribute('aria-checked', 'true')
  await expect(panel.locator('.acct-notice')).toHaveCount(0)
  await row.getByRole('switch', { name: 'hp' }).click()
  await expect(panel.locator('.acct-notice')).toHaveText(NOTE)
})

test('remove asks once, then removes and shows the note', async ({ page }) => {
  const hub = await accountsHub(page, { accounts: TWO, stopping: 1 })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  const row = panel.locator('.acct-row[data-account="acc1"]')
  await row.getByRole('button', { name: 'Remove Work' }).click()
  await expect(row).toContainText('Remove Work? Chats using it are stopped on every machine.')
  expect(hub.calls.filter((c) => c[0] === 'DELETE')).toEqual([])
  await row.getByRole('button', { name: 'Keep' }).click()
  await expect(row).not.toContainText('Remove Work?')
  await row.getByRole('button', { name: 'Remove Work' }).click()
  await row.getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(row).toHaveCount(0)
  await expect(panel.locator('.acct-row')).toHaveCount(1)
  await expect(panel.locator('.acct-notice')).toHaveText(`Stopping 1 chat. ${NOTE}`)
  expect(hub.calls.filter((c) => c[0] === 'DELETE')).toEqual([['DELETE', '/api/chat/accounts/acc1', null]])
  // Focus stayed inside the panel.
  expect(await page.evaluate(() => Boolean(document.activeElement?.closest('[data-modal="accounts"]')))).toBe(true)
})

test('a change refused for want of a session (403 needs_session): the hub words where it happened, and Confirm it is you', async ({ page }) => {
  const words = 'this needs a person on an enrolled device with an active session: confirm it is you there first'
  const hub = await accountsHub(page, { accounts: TWO, changeAnswer: { status: 403, body: { error: words, code: 'needs_session' } } })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  const row = panel.locator('.acct-row[data-account="acc1"]')
  await row.getByRole('switch', { name: 'omarchy2' }).click()
  await expect(row.locator('.dev-error')).toHaveText(words)
  await expect(row.getByRole('switch', { name: 'omarchy2' })).toHaveAttribute('aria-checked', 'false')
  await expect(panel.locator('.acct-row[data-account="acc2"] .dev-error')).toHaveCount(0)
  // The same step the Devices panel has.
  const minted = page.waitForRequest((r) => r.url().endsWith('/api/chat/session') && r.method() === 'POST')
  await row.getByRole('button', { name: 'Confirm it is you' }).click()
  await minted
  // With a session the same switch goes through, and the refusal is gone.
  hub.changeAnswer = null
  await row.getByRole('switch', { name: 'omarchy2' }).click()
  await expect(row.getByRole('switch', { name: 'omarchy2' })).toHaveAttribute('aria-checked', 'true')
  await expect(row.locator('.dev-error')).toHaveCount(0)
  // Paused (409) and a removal refused: the hub's words again.
  hub.changeAnswer = { status: 409, body: { error: 'approvals are paused until an admin verifies a machine', code: 'paused' } }
  await row.getByRole('button', { name: 'Remove Work' }).click()
  await row.getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(row.locator('.dev-error')).toHaveText('approvals are paused until an admin verifies a machine')
  await expect(panel.locator('.acct-row')).toHaveCount(2)
})

test('the panel is a modal boundary: Tab stays inside, Esc closes', async ({ page }) => {
  await accountsHub(page, { accounts: TWO })
  await page.goto(PAGE)
  const panel = await openAccountsFromMenu(page)
  const inside = () => page.evaluate(() => Boolean(document.activeElement?.closest('[data-modal="accounts"]')))
  const reached = new Set()
  for (let i = 0; i < 14; i++) {
    await page.keyboard.press('Tab')
    expect(await inside()).toBe(true)
    reached.add(await page.evaluate(() => document.activeElement.getAttribute('aria-label') || document.activeElement.textContent.trim()))
  }
  for (const name of ['Close', 'Remove Work', 'hp', 'omarchy2', 'Remove Personal', 'Add account']) expect([...reached]).toContain(name)
  // Every control has a name.
  expect(await panel.evaluate((el) => [...el.querySelectorAll('button, a, input')].filter((c) => !(c.getAttribute('aria-label') || c.textContent.trim() || c.labels?.length)).length)).toBe(0)
  await page.keyboard.press('Escape')
  await expect(panel).toHaveCount(0)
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

  test('at 390 px: the list, the switches and both sign-in steps fit, and every control is at least 44 px', async ({ page }) => {
    const hub = await accountsHub(page, { accounts: TWO })
    await page.goto(PAGE)
    const panel = await openAccountsFromMenu(page)
    await atRest(page)
    expect(await small(page)).toEqual([])
    expect(await fits(page)).toBe(true)
    // By touch: allow a machine, ask to remove.
    await panel.locator('.acct-row[data-account="acc2"]').getByRole('switch', { name: 'hp' }).tap()
    await expect(panel.locator('.acct-row[data-account="acc2"]').getByRole('switch', { name: 'hp' })).toHaveAttribute('aria-checked', 'true')
    await panel.getByRole('button', { name: 'Remove Work' }).tap()
    expect(await small(page)).toEqual([])
    expect(await fits(page)).toBe(true)
    await panel.getByRole('button', { name: 'Keep' }).tap()
    await panel.getByRole('button', { name: 'Add account' }).tap()
    expect(await small(page)).toEqual([])
    await panel.getByRole('button', { name: 'Continue' }).tap()
    await expect(panel.getByRole('link', { name: 'Open ChatGPT sign-in' })).toBeVisible()
    expect(await small(page)).toEqual([])
    expect(await fits(page)).toBe(true)
    // The field does not make iOS zoom (16 px), and the whole flow works by touch.
    expect(await panel.locator('#acct-address-input').evaluate((el) => parseFloat(getComputedStyle(el).fontSize))).toBeGreaterThanOrEqual(16)
    await panel.locator('#acct-address-input').fill(ADDRESS)
    await panel.getByRole('button', { name: 'Finish' }).tap()
    await expect(panel.locator('.acct-row')).toHaveCount(3)
    expect(await fits(page)).toBe(true)
    expect(hub.calls.filter((c) => c[1].includes('/signin/')).length).toBe(1)
  })
})
