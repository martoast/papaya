import { test, expect } from '@playwright/test'

// Settings > Devices and the enrolment step, against a stateful stand-in for
// the hub's device routes (the hub side is on chat-core-b7; its shapes are in
// docs/chat/progress/henry-b7.md): GET /api/chat/devices, PUT and DELETE
// /api/chat/devices/{nodeId}, POST /api/chat/session; every 4xx is {error, code}.

const CODE = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJ0123-_x'
const SELF = 'nSELF1CNTRL'
const HERE = { commandStatus: true, planMode: false, steer: false, queueEdit: false, attachments: false, approveHere: true, approval: 'here', models: ['opus'] }
const CONFIRM = { ...HERE, approveHere: false, approval: 'confirm' }

// The hub's device routes, in memory. `onEnrol` runs after a successful PUT
// of this node (the hub then sends every open socket of the node a new hello).
async function fakeHub(page, { worker = false, devices = [], enrolAnswer = null, relabelAnswer = null, onEnrol = async () => {} } = {}) {
  const hub = { devices: [...devices], calls: [] }
  const json = (route, status, body) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
  // The hub says chat is on (capabilities.chat), which is when the page asks for devices.
  await page.route('**/api/capabilities', async (route) => {
    const res = await route.fetch()
    json(route, 200, { ...(await res.json()), chat: true })
  })
  await page.route('**/api/chat/devices**', async (route) => {
    const req = route.request()
    const url = new URL(req.url())
    const node = decodeURIComponent(url.pathname.split('/').pop())
    hub.calls.push([req.method(), url.pathname, req.postDataJSON?.() ?? null])
    if (req.method() === 'GET') return json(route, 200, { devices: hub.devices, self: { nodeId: SELF, enrolled: hub.devices.some((d) => d.nodeId === SELF), worker } })
    if (req.method() === 'PUT') {
      const body = req.postDataJSON()
      const existing = hub.devices.find((d) => d.nodeId === node)
      if (existing) {
        if (relabelAnswer) return json(route, relabelAnswer.status, relabelAnswer.body)
        existing.label = body.label
        return json(route, 200, existing)
      }
      if (enrolAnswer) return json(route, enrolAnswer.status, enrolAnswer.body)
      if (body.proof !== CODE) return json(route, 403, { error: 'that enrolment code is not valid', code: 'bad_code' })
      const d = { nodeId: node, label: body.label, role: 'person', enrolledBy: 'owner@example.com', enrolledAt: 1764655200000 }
      hub.devices.push(d)
      await onEnrol()
      return json(route, 200, d)
    }
    if (req.method() === 'DELETE') {
      hub.devices = hub.devices.filter((d) => d.nodeId !== node)
      return route.fulfill({ status: 204 })
    }
    return route.continue()
  })
  await page.route('**/api/chat/session', async (route) => {
    hub.calls.push([route.request().method(), '/api/chat/session', null])
    await route.fulfill({ status: 204 })
  })
  return hub
}

async function openFromMenu(page) {
  await page.locator('#more').click()
  await page.locator('#devices-item').click()
  await expect(page.locator('[data-modal="devices"]')).toBeVisible()
}

test('enrol this device from Settings: the code is checked first, then enrolled, then Confirm it is you', async ({ page }) => {
  const hub = await fakeHub(page)
  await page.goto('/')
  await openFromMenu(page)
  const panel = page.locator('[data-modal="devices"]')
  await expect(panel.locator('#dev-title')).toBeFocused()
  // 127.0.0.1 is a secure context: no HTTPS warning, nothing blocked.
  await expect(panel.locator('.dev-warn')).toHaveCount(0)
  await expect(panel).toContainText('No device is enrolled yet.')
  // A wrong shape never leaves the page.
  await panel.locator('#dev-code-input').fill(CODE.slice(0, 40))
  await panel.locator('#dev-code-input').blur()
  await expect(panel.locator('#dev-code-help')).toHaveText('A Papaya code is 43 characters; this one is 40.')
  await expect(panel.getByRole('button', { name: 'Enrol this device' })).toBeDisabled()
  // A right code, pasted with a line break; a label.
  await panel.locator('#dev-code-input').fill(`${CODE.slice(0, 20)}\n${CODE.slice(20)}`)
  await panel.locator('#dev-label-input').fill('Work laptop')
  await panel.getByRole('button', { name: 'Enrol this device' }).click()
  await expect(panel).toContainText('Enrolled as Work laptop. Next: Confirm it is you.')
  expect(hub.calls.find((c) => c[0] === 'PUT')).toEqual(['PUT', `/api/chat/devices/${SELF}`, { label: 'Work laptop', proof: CODE }])
  await expect(panel.locator('.dev-row', { hasText: 'Work laptop' })).toContainText('this device')
  // Enrolling did not sign in: Confirm it is you is its own step.
  expect(hub.calls.some((c) => c[1] === '/api/chat/session')).toBe(false)
  const minted = page.evaluate(() => new Promise((r) => window.addEventListener('papaya:chat-session', () => r(true), { once: true })))
  await panel.getByRole('button', { name: 'Confirm it is you' }).click()
  expect(await minted).toBe(true)
  // No chat is open to read a new hello: requested, not claimed.
  await expect(panel).toContainText('Confirmation requested. It is checked when a chat is open')
  await expect(panel).not.toContainText('approving from this device is on')
  // Esc closes.
  await page.keyboard.press('Escape')
  await expect(page.locator('[data-modal="devices"]')).toHaveCount(0)
})

test('refusals in words, from their codes; a device that runs agents gets no form', async ({ page }) => {
  await fakeHub(page, { enrolAnswer: { status: 403, body: { error: 'x', code: 'not_self' } } })
  await page.goto('/')
  await openFromMenu(page)
  const panel = page.locator('[data-modal="devices"]')
  await panel.locator('#dev-code-input').fill(CODE)
  await panel.getByRole('button', { name: 'Enrol this device' }).click()
  await expect(panel.locator('.dev-error')).toHaveText('A code enrols only the device you are using now.')
  await page.keyboard.press('Escape')

  await page.unrouteAll()
  await fakeHub(page, { worker: true })
  await page.goto('/')
  await openFromMenu(page)
  await expect(page.locator('[data-modal="devices"]')).toContainText('This device runs agents (it is a machine in Papaya), so it can never approve.')
  await expect(page.locator('#dev-code-input')).toHaveCount(0)
})

test('a wrong code says so; rename needs a session; remove asks first', async ({ page }) => {
  const other = { nodeId: 'nPHONE2', label: 'Phone', role: 'person', enrolledBy: 'owner@example.com', enrolledAt: 1764655200000 }
  const hub = await fakeHub(page, { devices: [other], relabelAnswer: { status: 403, body: { error: 'x', code: 'needs_session' } } })
  await page.goto('/')
  await openFromMenu(page)
  const panel = page.locator('[data-modal="devices"]')
  await panel.locator('#dev-code-input').fill(CODE.replace('a', 'b'))
  await panel.getByRole('button', { name: 'Enrol this device' }).click()
  await expect(panel.locator('form.dev-form .dev-error')).toContainText('That code is not valid: wrong, already used, or expired.')
  const row = panel.locator('.dev-row[data-node="nPHONE2"]')
  await row.getByRole('button', { name: 'Rename' }).click()
  await row.getByRole('textbox', { name: 'New name' }).fill('Old phone')
  await row.getByRole('button', { name: 'Save' }).click()
  await expect(row.locator('.dev-error')).toContainText('This needs an enrolled device with an active session')
  await row.getByRole('button', { name: 'Cancel' }).click()
  await row.getByRole('button', { name: 'Remove' }).click()
  await expect(row).toContainText('Remove Phone? It can no longer approve.')
  await row.getByRole('button', { name: 'Remove' }).click()
  await expect(panel).toContainText('No device is enrolled yet.')
  expect(hub.calls.filter((c) => c[0] === 'DELETE')).toEqual([['DELETE', '/api/chat/devices/nPHONE2', null]])
})

test('from the approval card: Enrol this device → enrolled → Confirm it is you → one approval', async ({ page }) => {
  await fakeHub(page, {
    // After the PUT the hub sends every open socket of this node a new hello: enrol becomes confirm.
    onEnrol: async () => {
      await page.evaluate((caps) => window.papayaChatMock.setHello(caps), CONFIRM)
    },
  })
  await page.goto('/?chat-fixture=10-requests&chat-realtime=0&chat-caps=commandStatus,approval=enrol')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.waitingFor?.requestId ?? null)).toBe('a_1')
  const card = page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-card')
  await expect(card.getByRole('button', { name: 'Enrol this device' })).toBeVisible()
  await expect(page.locator('.chat-header .chat-enrol')).toBeVisible()
  await expect(page.locator('.chat-banner-request').getByRole('button', { name: 'Deny' })).toBeDisabled()
  await card.getByRole('button', { name: 'Enrol this device' }).click()
  const panel = page.locator('[data-modal="devices"]')
  await panel.locator('#dev-code-input').fill(CODE)
  await panel.getByRole('button', { name: 'Enrol this device' }).click()
  await expect(panel).toContainText('Next: Confirm it is you.')
  // The card already follows the new hello.
  await expect(card.locator('.chat-confirm')).toBeVisible()
  // Confirming in the panel reconnects the chat; the hub then says "here".
  await page.evaluate((caps) => window.papayaChatMock.setHello(caps, { now: false }), HERE)
  const subs = () => page.evaluate(() => window.papayaChatMock.received.filter((c) => c.type === 'thread.subscribe').length)
  const before = await subs()
  await panel.getByRole('button', { name: 'Confirm it is you' }).click()
  await expect.poll(subs).toBe(before + 1)
  // Confirmed only now: the new connection's hello said "here".
  await expect(panel).toContainText('Confirmed: approving from this device is on.')
  await page.keyboard.press('Escape')
  await expect(page.locator('.chat-banner-request').getByRole('button', { name: 'Deny' })).toBeEnabled()
  await page.locator('.chat-input').fill('Use npm ci instead.')
  await page.locator('.chat-input').press('Enter')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.waitingFor?.requestId ?? null)).toBe('a_3')
  expect(await page.evaluate(() => window.papayaChatMock.mismatches)).toEqual([])
})

test('a session POST that succeeds, then a hello that does not authorise: Settings says what the hello says', async ({ page }) => {
  await fakeHub(page, { devices: [{ nodeId: SELF, label: 'Work laptop', role: 'person', enrolledBy: 'owner@example.com', enrolledAt: 1 }] })
  await page.goto('/?chat-fixture=10-requests&chat-realtime=0&chat-caps=commandStatus,approval=confirm')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.waitingFor?.requestId ?? null)).toBe('a_1')
  // The new connection will say approvals are paused.
  await page.evaluate((caps) => window.papayaChatMock.setHello(caps, { now: false }), { ...CONFIRM, approval: 'paused' })
  await openFromMenu(page)
  const panel = page.locator('[data-modal="devices"]')
  await panel.getByRole('button', { name: 'Confirm it is you' }).click()
  await expect(panel).toContainText('Approvals are paused until an admin verifies a machine.')
  await expect(panel).not.toContainText('approving from this device is on')
  await page.keyboard.press('Escape')
  await expect(page.locator('.chat-banner-request').getByRole('button', { name: 'Deny' })).toBeDisabled()
  await expect(page.locator('.chat-banner-request')).toContainText('Approvals are paused')
})

test('the panel is a modal boundary: Tab and Shift+Tab stay inside, the chat underneath is inert, zero chat commands, focus restored', async ({ page }) => {
  await fakeHub(page)
  await page.goto('/?chat-fixture=10-requests&chat-realtime=0&chat-caps=commandStatus,approval=enrol')
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.waitingFor?.requestId ?? null)).toBe('a_1')
  const opener = page.locator('.chat-row[data-item-id="claude:approval:a1"] .chat-card').getByRole('button', { name: 'Enrol this device' })
  await opener.focus()
  const before = await page.evaluate(() => window.papayaChatMock.received.filter((c) => c.type !== 'ping').length)
  await page.keyboard.press('Enter')
  const panel = page.locator('[data-modal="devices"]')
  await expect(panel.locator('#dev-code-input')).toBeVisible()
  expect(await page.evaluate(() => Boolean(document.querySelector('.chat')?.closest('[inert]')))).toBe(true)
  const inside = () => page.evaluate(() => Boolean(document.activeElement?.closest('[data-modal="devices"]')))
  for (let i = 0; i < 12; i++) {
    await page.keyboard.press('Tab')
    expect(await inside()).toBe(true)
  }
  for (let i = 0; i < 12; i++) {
    await page.keyboard.press('Shift+Tab')
    expect(await inside()).toBe(true)
  }
  // Keys the chat would act on, while the panel is up.
  await panel.locator('#dev-title').focus()
  for (const key of ['Enter', '1', 'Control+.']) await page.keyboard.press(key)
  expect(await page.evaluate(() => window.papayaChatMock.received.filter((c) => c.type !== 'ping').length)).toBe(before)
  await page.keyboard.press('Escape')
  await expect(panel).toHaveCount(0)
  expect(await page.evaluate(() => document.querySelector('[inert]') === null || !document.querySelector('.chat')?.closest('[inert]'))).toBe(true)
  await expect(opener).toBeFocused()
})

test.describe('a page that is not a secure context (plain HTTP on a tailnet name)', () => {
  test.use({ baseURL: 'http://papaya.test:8099', launchOptions: { args: ['--host-resolver-rules=MAP papaya.test 127.0.0.1'] } })
  test('neither the one-time code nor the confirmation request is sent; the HTTPS next step is said', async ({ page }) => {
    const hub = await fakeHub(page, { devices: [{ nodeId: 'nPHONE2', label: 'Phone', role: 'person', enrolledBy: 'owner@example.com', enrolledAt: 1 }] })
    await page.goto('/?chat-fixture=10-requests&chat-realtime=0&chat-caps=commandStatus,approval=confirm')
    expect(await page.evaluate(() => window.isSecureContext)).toBe(false)
    await expect.poll(() => page.evaluate(() => window.papayaChatMock?.waitingFor?.requestId ?? null)).toBe('a_1')
    // The card's Confirm it is you: refused here, with the reason.
    await page.locator('.chat-header .chat-confirm').click()
    await expect(page.locator('.chat-header .chat-gate')).toContainText('Approvals need Papaya over HTTPS')
    // Settings: the warning with the next step; the code cannot be submitted.
    await openFromMenu(page)
    const panel = page.locator('[data-modal="devices"]')
    await expect(panel.locator('.dev-warn')).toContainText('Open Papaya at its https:// address')
    await panel.locator('#dev-code-input').fill(CODE)
    await expect(panel.getByRole('button', { name: 'Enrol this device' })).toBeDisabled()
    await panel.locator('#dev-code-input').press('Enter')
    await page.waitForTimeout(300)
    expect(hub.calls.filter((c) => c[0] === 'PUT' || c[1] === '/api/chat/session')).toEqual([])
  })
})

test.describe('touch', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  test('the panel controls are 44 px and the sheet fits the screen', async ({ page }) => {
    await fakeHub(page, { devices: [{ nodeId: 'nPHONE2', label: 'Phone', role: 'person', enrolledBy: 'owner@example.com', enrolledAt: 1 }] })
    await page.goto('/')
    await openFromMenu(page)
    // Measured at rest: the sheet opens with a short scale animation (glass.css lg-pop).
    await page.waitForFunction(() => document.getAnimations().every((a) => a.playState !== 'running'))
    const small = await page.evaluate(() =>
      [...document.querySelectorAll('[data-modal="devices"] button, [data-modal="devices"] input')]
        .map((el) => [el.className + ' ' + el.textContent.trim().slice(0, 20), el.getBoundingClientRect()])
        .filter(([, r]) => r.width && (r.width < 43.5 || r.height < 43.5))
        .map(([w, r]) => `${w} ${Math.round(r.width)}x${Math.round(r.height)}`),
    )
    expect(small).toEqual([])
    expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
  })
})
