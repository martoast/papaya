import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Shared chats across linked Papayas (shared/; Alex, 2026-12-19, "like
// Google Drive", with Vel first), against stand-ins of the hub's routes:
// the owner shares a chat from its menu; the person it is shared with sees
// it under "Shared with me", reads it live, and as a collaborator messages
// the agent and stops it; approvals stay the owner's.

const T0 = Date.now()
const json = (route, status, body) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })

test('the owner shares a chat with a person on a linked Papaya, and takes it back', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Boxly', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 }] })
  const state = { shares: [], posts: [], deletes: [] }
  await page.route('**/api/federation/links', (route) =>
    json(route, 200, {
      available: true,
      links: [
        { id: 'l1', label: "Vel's Papaya", owner: 'vel@example.com', status: 'active' },
        { id: 'l2', label: 'Old', owner: 'o@example.com', status: 'waiting' },
      ],
    }),
  )
  await page.route(/\/api\/shares(\/[^/?]+)?(\?.*)?$/, async (route) => {
    const req = route.request()
    if (req.method() === 'GET') return json(route, 200, state.shares)
    if (req.method() === 'DELETE') {
      const id = new URL(req.url()).pathname.split('/').pop()
      state.deletes.push(id)
      state.shares = state.shares.filter((s) => s.id !== id)
      return route.fulfill({ status: 204, body: '' })
    }
    const body = req.postDataJSON()
    state.posts.push(body)
    const s = { id: 's1', linkLabel: "Vel's Papaya", createdAt: T0, ...body }
    state.shares.push(s)
    return json(route, 201, s)
  })
  await page.goto('/')
  await page.locator('#side .nav-card', { hasText: 'Boxly' }).click()
  await page.locator('.chat-host[data-chat-tab-id="chat:t_a"]').getByRole('button', { name: 'More options' }).click()
  await page.getByRole('menuitem', { name: 'Share…' }).click()
  const sheet = page.getByRole('dialog', { name: 'Share “Boxly”' })
  await expect(sheet).toContainText('Not shared with anyone yet.')
  // Only the active link is offered; the login is its owner's.
  await expect(sheet.getByRole('combobox')).toHaveValue('l1')
  await expect(sheet.locator('select option')).toHaveCount(1)
  await expect(sheet.getByRole('textbox', { name: 'Their login' })).toHaveValue('vel@example.com')
  await sheet.getByRole('radio', { name: /Collaborator/ }).check()
  await sheet.getByRole('button', { name: 'Share', exact: true }).click()
  await expect.poll(() => state.posts).toEqual([{ kind: 'thread', targetId: 't_a', linkId: 'l1', login: 'vel@example.com', role: 'collaborator' }])
  await expect(sheet.locator('.share-item')).toHaveText(/vel@example\.com on Vel's Papaya · Collaborator/)
  await sheet.getByRole('button', { name: 'Stop sharing with vel@example.com' }).click()
  await expect.poll(() => state.deletes).toEqual(['s1'])
  await expect(sheet).toContainText('Not shared with anyone yet.')
})

async function receiverHub(page, { role = 'collaborator', status = 'running' } = {}) {
  const state = { messages: [], interrupts: 0, sinces: [] }
  const items = [
    { id: 'i1', type: 'user_message', status: 'completed', pos: 1, payload: { text: 'Price the XS box please' }, updatedAt: T0 - 9000 },
    { id: 'i2', type: 'assistant_message', status: 'completed', pos: 2, payload: { text: 'The XS box is **$1,200 MXN**.' }, updatedAt: T0 - 8000 },
    { id: 'i3', type: 'approval', status: 'pending', pos: 3, payload: { title: 'Run deploy?' }, updatedAt: T0 - 7000 },
    { id: 'i4', type: 'media', status: 'completed', pos: 4, payload: { file: { id: 'med' + '7'.repeat(32), kind: 'file', name: 'quote.pdf', mime: 'application/pdf', size: 2048 } }, updatedAt: T0 - 6000 },
  ]
  await page.route('**/api/shared', (route) =>
    json(route, 200, [{ link: 'l1', linkLabel: "Alex's Papaya", id: 't9', name: 'Boxly pricing', owner: 'alex@example.com', agent: 'claude', status, updatedAt: T0, role }]),
  )
  await page.route(/\/api\/shared\/l1\/t9\/.*/, async (route) => {
    const req = route.request()
    const url = new URL(req.url())
    if (url.pathname.endsWith('/items')) {
      const since = Number(url.searchParams.get('since'))
      state.sinces.push(since)
      return json(route, 200, { thread: { status, name: 'Boxly pricing' }, items: since ? [] : items })
    }
    if (url.pathname.endsWith('/messages')) {
      state.messages.push(req.postDataJSON())
      return json(route, 200, { delivery: 'started', runId: 'r2' })
    }
    if (url.pathname.endsWith('/interrupt')) {
      state.interrupts++
      return json(route, 200, {})
    }
    return route.fulfill({ status: 404, body: '' })
  })
  return state
}

for (const vp of [
  { name: 'desktop', size: { width: 1280, height: 820 } },
  { name: 'phone', size: { width: 390, height: 844 } },
]) {
  test(`${vp.name}: a chat shared with me reads live; as a collaborator I message and stop it`, async ({ page }) => {
    await page.setViewportSize(vp.size)
    await page.goto('/healthz')
    await page.evaluate(() => localStorage.clear())
    await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Mine', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 }] })
    const state = await receiverHub(page)
    await page.goto('/')
    if (vp.name === 'phone') await page.locator('.ph-tabbar').getByRole('button', { name: 'Chats', exact: true }).click()
    const group = page.getByRole('region', { name: 'Shared with me' })
    await expect(group).toBeVisible()
    const row = group.locator('.shared-row', { hasText: 'Boxly pricing' })
    await expect(row).toContainText("alex · via Alex's Papaya")
    await expect(row).toContainText('Collaborator')
    await row.click()
    const chat = page.locator('.shared-layer .shared-chat')
    await expect(chat.locator('.shared-sub')).toHaveText("alex's chat · via Alex's Papaya · Collaborator · Claude, alex's quota")
    await expect(chat).toContainText('Price the XS box please')
    await expect(chat.locator('strong')).toHaveText('$1,200 MXN')
    await expect(chat).toContainText('Waiting for alex to answer (an approval).')
    await expect(chat.locator('a.chat-media-file')).toHaveAttribute('href', '/api/shared/l1/t9/media/med' + '7'.repeat(32))
    // It keeps polling, from the newest it holds.
    await expect.poll(() => state.sinces.length).toBeGreaterThan(1)
    expect(state.sinces.at(-1)).toBe(T0 - 6000)
    await chat.getByRole('textbox', { name: 'Message Boxly pricing' }).fill('Also the S box')
    await chat.getByRole('button', { name: 'Send' }).click()
    await expect.poll(() => state.messages.map((m) => m.text)).toEqual(['Also the S box'])
    expect(state.messages[0].clientId).toMatch(/^sh-/)
    await chat.getByRole('button', { name: 'Stop' }).click()
    await expect.poll(() => state.interrupts).toBe(1)
    const box = await chat.boundingBox()
    expect(box.x + box.width).toBeLessThanOrEqual(vp.size.width + 1)
    await chat.getByRole('button', { name: 'Back' }).click()
    await expect(page.locator('.shared-layer')).toHaveCount(0)
  })
}

test('a viewer reads only', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Mine', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 }] })
  await receiverHub(page, { role: 'viewer', status: 'idle' })
  await page.goto('/')
  await page.getByRole('region', { name: 'Shared with me' }).locator('.shared-row').click()
  const chat = page.locator('.shared-layer .shared-chat')
  await expect(chat).toContainText('You can view this chat; alex shared it read-only.')
  await expect(chat.getByRole('textbox')).toHaveCount(0)
  await expect(chat.getByRole('button', { name: 'Stop' })).toHaveCount(0)
  // Opening one of my own chats takes the main area back.
  await page.locator('#side .nav-card', { hasText: 'Mine' }).click()
  await expect(page.locator('.shared-layer')).toHaveCount(0)
})

test('a teammate answers on their own account in a chat shared on this Papaya (P1)', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Mine', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 }] })
  const messages = []
  const consents = []
  await page.route('**/api/shared', (route) =>
    json(route, 200, [{ link: 'local', linkLabel: 'this Papaya', id: 't9', name: 'Boxly pricing', owner: 'alex@example.com', agent: 'claude', status: 'idle', updatedAt: T0, role: 'collaborator', seatAllowed: true }]),
  )
  await page.route('**/api/chat/my-accounts', (route) => json(route, 200, [{ id: 'acct_vel', driver: 'claude', label: 'Claude', owner: 'vel@example.com', state: 'ok' }]))
  await page.route(/\/api\/shared\/local\/t9\/.*/, async (route) => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/items')) return json(route, 200, { thread: { status: 'idle', name: 'Boxly pricing' }, items: [] })
    if (url.pathname.endsWith('/messages')) {
      messages.push(route.request().postDataJSON())
      return json(route, 200, { delivery: 'queued', runId: 'r2' })
    }
    if (url.pathname.endsWith('/seat')) {
      consents.push(route.request().postDataJSON())
      return json(route, 200, { seatConsented: true })
    }
    return route.fulfill({ status: 404, body: '' })
  })
  await page.goto('/')
  await page.getByRole('region', { name: 'Shared with me' }).locator('.shared-row', { hasText: 'Boxly pricing' }).click()
  const picker = page.getByRole('combobox', { name: 'Answer with' })
  await expect(picker).toBeVisible()
  await picker.selectOption({ label: 'Your Claude' })
  await page.getByRole('textbox', { name: /Message Boxly pricing/ }).fill('on my own quota')
  await page.getByRole('button', { name: 'Send' }).click()
  // She agrees first: her sign-in runs on the owner's machine.
  const ask = page.getByRole('alertdialog', { name: 'Use your own account here?' })
  await expect(ask).toContainText("Your Claude sign-in will be usable on alex's machine")
  expect(messages).toEqual([])
  await ask.getByRole('button', { name: 'I agree' }).click()
  await expect.poll(() => consents).toEqual([{ consent: true }])
  await page.getByRole('button', { name: 'Send' }).click()
  await expect.poll(() => messages.map((m) => [m.text, m.driver?.account])).toEqual([['on my own quota', 'hub:acct_vel']])
})

test('on a linked Papaya, a collaborator answers on their own Papaya with their own model (P2)', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Mine', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 }] })
  const aways = []
  const sends = []
  const items = [
    { id: 'u1', type: 'user_message', status: 'completed', pos: 1, payload: { text: 'Price the XS box' }, updatedAt: T0 - 9000 },
    { id: 'aw1', type: 'away', status: 'completed', pos: 2, payload: { from: 'vel@example.com', hub: 'Vel', model: 'Claude opus', question: 'Cheaper option?', answer: 'Try **$1,000 MXN**.' }, updatedAt: T0 - 8000 },
  ]
  await page.route('**/api/shared', (route) =>
    json(route, 200, [{ link: 'l1', linkLabel: "Alex's Papaya", id: 't9', name: 'Boxly pricing', owner: 'alex@example.com', agent: 'claude', status: 'idle', updatedAt: T0, role: 'collaborator' }]),
  )
  await page.route(/\/api\/shared\/l1\/t9\/.*/, async (route) => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/items')) return json(route, 200, { thread: { status: 'idle', name: 'Boxly pricing' }, items: Number(url.searchParams.get('since')) ? [] : items })
    if (url.pathname.endsWith('/away') && route.request().method() === 'POST') {
      aways.push(route.request().postDataJSON())
      return json(route, 200, { lease: 'aw1', mirror: 't_m', runId: 'r_m' })
    }
    if (url.pathname.endsWith('/away')) return json(route, 200, { status: 'ready', lease: 'aw1', answer: 'MY-ANSWER', model: 'Claude opus', usedTools: false })
    if (url.pathname.endsWith('/away/aw1/send')) {
      sends.push(1)
      return json(route, 200, { status: 'sent' })
    }
    return route.fulfill({ status: 404, body: '' })
  })
  await page.goto('/')
  await page.getByRole('region', { name: 'Shared with me' }).locator('.shared-row', { hasText: 'Boxly pricing' }).click()
  const chat = page.locator('.shared-layer .shared-chat')
  await expect(chat.locator('.chat-away-head')).toHaveText('vel answered with Claude opus on their Papaya (Vel)')
  await expect(chat.locator('.chat-away-answer strong')).toHaveText('$1,000 MXN')
  await chat.getByRole('checkbox', { name: 'Answer on my Papaya with my own model' }).check()
  await chat.getByRole('textbox', { name: /Message Boxly pricing/ }).fill('my take')
  await chat.getByRole('button', { name: 'Send' }).click()
  await expect.poll(() => aways).toEqual([{ text: 'my take' }])
  // She reads it before it is sent.
  const ready = chat.getByRole('region', { name: "Your Papaya's answer" })
  await expect(ready).toContainText('MY-ANSWER')
  expect(sends).toEqual([])
  await ready.getByRole('button', { name: "Send to alex's chat" }).click()
  await expect.poll(() => sends.length).toBe(1)
  await expect(chat).toContainText('Sent to the chat.')
})
