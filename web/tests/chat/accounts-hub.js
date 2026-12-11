import { phonePlace } from './live-hub.js'
import { expect } from '@playwright/test'

// A stateful stand-in for the hub's provider accounts routes
// (internal/httpapi/chat_accounts.go), and for everything else the page asks
// at launch, so the spec needs no Go server: every /api call is answered here.

export const NOTE = 'A token already handed to a machine keeps working until it expires, up to about an hour.'
export const SIGN_IN_URL = 'https://auth.openai.com/oauth/authorize?client_id=dynamic_agent_client&state=STATE-SECRET-1'
export const ADDRESS = 'http://127.0.0.1:1455/auth/callback?code=CODE-SECRET-1&state=STATE-SECRET-1&client_id=oaiapp_x'
const T0 = 1764655200000

export const account = (o = {}) => ({ id: 'acc1', driver: 'codex', kind: 'subscription', label: 'ChatGPT', state: 'ok', machines: [], addedAt: T0, ...o })

/**
 * @param {import('@playwright/test').Page} page
 * @param {object} [o]
 * @param {object[]} [o.accounts]
 * @param {boolean} [o.signIn]       the hub can run a ChatGPT sign-in
 * @param {{status: number, body: object}|null} [o.listAnswer]    instead of the list (404 accounts_off, 403)
 * @param {{status: number, body: object}|null} [o.changeAnswer]  instead of doing a grant, revoke or removal
 * @param {Array<{status: number, body: object}>} [o.finishAnswers]  one per finish, before the hub's own answer
 * @param {number} [o.ttl]           how long a sign-in waits, ms
 * @param {number} [o.stopping]      chats a revoke or removal stops
 */
export async function accountsHub(page, { accounts = [], signIn = true, listAnswer = null, changeAnswer = null, finishAnswers = [], ttl = 600_000, stopping = 0 } = {}) {
  const hub = { accounts: accounts.map((a) => ({ ...a, machines: [...a.machines] })), calls: [], attempts: new Map(), n: 0, changeAnswer, finishAnswers: [...finishAnswers], stopping, unanswered: [] }
  const json = (route, status, body) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
  // Registered first, so asked last: anything the spec did not expect.
  await page.route('**/api/**', (route) => {
    hub.unanswered.push(`${route.request().method()} ${new URL(route.request().url()).pathname}`)
    return json(route, 404, { error: 'not in this test' })
  })
  for (const [path, body] of [
    ['sessions', []],
    ['hosts', []],
    ['resumable', []],
    ['threads', { threads: [], machines: [] }],
  ]) {
    await page.route(`**/api/${path}`, (route) => json(route, 200, body))
  }
  await page.route('**/api/setup', (route) => json(route, 404, { error: 'setup is not available' }))
  await page.route('**/api/team', (route) => json(route, 404, { error: 'setup is not available' }))
  await page.route('**/api/themes**', (route) => json(route, 404, { error: 'no themes here' }))
  await page.route('**/api/capabilities', (route) =>
    json(route, 200, { transcription: false, maxUploadMB: 32, maxAudioMB: 25, maxSessions: 20, defaultUser: '', voiceSettable: false, role: 'admin', chat: true }),
  )
  await page.route('**/api/chat/devices', (route) =>
    json(route, 200, { devices: [{ nodeId: 'nSELF', label: 'This browser', role: 'person', enrolledBy: 'owner@example.com', enrolledAt: T0 }], self: { nodeId: 'nSELF', enrolled: true, worker: false } }),
  )
  await page.route('**/api/chat/session', (route) => json(route, 200, { expiresAt: Date.now() + 12 * 3600_000 }))
  await page.route('**/api/chat/machines', (route) =>
    json(route, 200, {
      machines: ['hp', 'omarchy2'],
      selected: true,
      configured: [
        { name: 'hp', chat: 'allowed' },
        { name: 'mini', chat: 'not_allowed' },
        { name: 'omarchy2', chat: 'allowed' },
      ],
    }),
  )
  await page.route(/\/api\/chat\/accounts(\/.*)?$/, async (route) => {
    const req = route.request()
    const method = req.method()
    const path = new URL(req.url()).pathname
    const parts = path.split('/').slice(4).map(decodeURIComponent) // after /api/chat/accounts
    let body = null
    try {
      body = req.postDataJSON()
    } catch {
      body = null
    }
    hub.calls.push([method, path, body])
    if (listAnswer && method === 'GET') return json(route, listAnswer.status, listAnswer.body)
    if (method === 'GET' && parts.length === 0) return json(route, 200, { accounts: hub.accounts, signIn })
    if (method === 'POST' && parts[0] === 'signin' && parts.length === 1) {
      if (body?.driver !== 'codex' || !body?.label) return json(route, 400, { error: 'expected {"driver":"codex","label":"a name for the account"}', code: 'forbidden' })
      const id = `ATTEMPT-SECRET-${++hub.n}`
      hub.attempts.set(id, body.label)
      return json(route, 200, { attempt: id, url: SIGN_IN_URL, expiresAt: Date.now() + ttl })
    }
    if (method === 'POST' && parts[0] === 'signin' && parts.length === 2) {
      // Used once, whatever comes of it.
      const label = hub.attempts.get(parts[1])
      hub.attempts.delete(parts[1])
      if (label === undefined) return json(route, 404, { error: 'that sign-in is not waiting any more; start again', code: 'sign_in_failed' })
      const answer = hub.finishAnswers.shift()
      if (answer) return json(route, answer.status, answer.body)
      if (body?.address !== ADDRESS) return json(route, 400, { error: 'that address does not belong to this sign-in', code: 'sign_in_failed' })
      const a = account({ id: `acc${hub.accounts.length + 1}-new`, label, identity: 'o…@example.com', plan: 'Plus' })
      hub.accounts.push(a)
      return json(route, 200, a)
    }
    if (method === 'POST' && parts[0] === 'token' && parts.length === 1) {
      if (hub.changeAnswer) return json(route, hub.changeAnswer.status, hub.changeAnswer.body)
      if (body?.driver !== 'claude' || !body?.label) return json(route, 400, { error: 'expected {"driver":"claude","label":"Claude 1","token":"<token>"}', code: 'forbidden' })
      if (!String(body?.token || '').startsWith('sk-ant-oat01-')) {
        return json(route, 400, { error: 'that does not look like a Claude setup token (expected sk-ant-oat01-…)', code: 'sign_in_failed' })
      }
      const a = account({ id: `acc${hub.accounts.length + 1}-claude`, driver: 'claude', kind: 'api_key', label: body.label, identity: '', plan: '' })
      hub.accounts.push(a)
      return json(route, 200, a)
    }
    const a = hub.accounts.find((x) => x.id === parts[0])
    if (hub.changeAnswer) return json(route, hub.changeAnswer.status, hub.changeAnswer.body)
    if (!a) return json(route, 404, { error: 'no such account', code: 'no_such_account' })
    const done = (n) => json(route, 200, { accounts: hub.accounts, stopping: n, note: NOTE })
    if (method === 'PATCH' && parts.length === 1) {
      if (!body?.label?.trim()) return json(route, 400, { error: 'the account needs a name of at most 60 characters', code: 'forbidden' })
      a.label = body.label.trim()
      return json(route, 200, { account: a, accounts: hub.accounts })
    }
    if (parts[1] === 'machines' && parts.length === 3) {
      if (method === 'PUT') {
        if (!a.machines.includes(parts[2])) a.machines.push(parts[2])
        return done(0)
      }
      if (method === 'DELETE') {
        a.machines = a.machines.filter((m) => m !== parts[2])
        return done(hub.stopping)
      }
    }
    if (method === 'DELETE' && parts.length === 1) {
      hub.accounts = hub.accounts.filter((x) => x.id !== a.id)
      return done(hub.stopping)
    }
    return json(route, 404, { error: 'not found' })
  })
  return hub
}

/** Opens Settings > Accounts from wherever this page keeps its menu. */
export async function openAccountsFromMenu(page) {
  await page.locator('#side .nav-places, #side .ph, #more').first().waitFor({ timeout: 3000 }).catch(() => {})
  if (await page.locator('#side .ph').count()) await phonePlace(page, 'Accounts')
  else if (await page.locator('#side .nav-places').count()) await page.locator('#side .nav-places').getByRole('button', { name: 'Accounts' }).click()
  else (await openMenu(page), await page.locator('#accounts-item').click())
  const panel = page.locator('[data-modal="accounts"]')
  await expect(panel).toBeVisible()
  await expect(panel.locator('#acct-title')).toBeFocused()
  return panel
}

/** The menu, open: the sidebar's foot, a phone's Settings tab, or the top bar's More. */
export async function openMenu(page) {
  const foot = page.locator('#side .nav-foot, #side .ph')
  await foot.first().waitFor({ timeout: 3000 }).catch(() => {})
  if (await page.locator('#side .ph').count()) await page.getByRole('button', { name: 'Settings', exact: true }).click()
  else if (!(await foot.count())) await page.locator('#more').click()
}
