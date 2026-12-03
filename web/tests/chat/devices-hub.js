import { expect } from '@playwright/test'

// A stateful stand-in for the hub's device routes (internal/httpapi/chat_caller.go, chat_codes.go).

export const CODE = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJ0123-_x'
export const SELF = 'nSELF1CNTRL'
export const HERE = { commandStatus: true, planMode: false, steer: false, queueEdit: false, attachments: false, approveHere: true, approval: 'here', models: ['opus'] }
export const CONFIRM = { ...HERE, approveHere: false, approval: 'confirm' }

// The hub's device routes, in memory. `onEnrol` runs after a successful PUT
// of this node (the hub then sends every open socket of the node a new hello).
export async function fakeHub(page, { worker = false, devices = [], enrolAnswer = null, relabelAnswer = null, sessionAnswer = null, onEnrol = async () => {} } = {}) {
  const hub = { devices: [...devices], calls: [] }
  const json = (route, status, body) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
  // The hub says chat is on (capabilities.chat), which is when the page asks for devices.
  await page.route('**/api/capabilities', async (route) => {
    // The real server is on 127.0.0.1; a tailnet name used by a test resolves only in the browser.
    const u = new URL(route.request().url())
    u.hostname = '127.0.0.1'
    const res = await route.fetch({ url: u.toString() })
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
  // As the hub answers (chat_caller.go mintSession): 200 {expiresAt}.
  await page.route('**/api/chat/session', async (route) => {
    hub.calls.push([route.request().method(), '/api/chat/session', null])
    if (sessionAnswer) return json(route, sessionAnswer.status, sessionAnswer.body)
    await json(route, 200, { expiresAt: Date.now() + 12 * 3600 * 1000 })
  })
  return hub
}

export async function openFromMenu(page) {
  // With chat on, the page's controls are in the sidebar's foot (no top bar).
  // On a phone: the Settings tab's Devices row.
  const foot = page.locator('#side .nav-foot, #side .ph')
  await foot.first().waitFor({ timeout: 5000 }).catch(() => {})
  if (await page.locator('#side .ph').count()) {
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await page.locator('.ph-setting[data-menu="devices"]').click()
  } else if (await foot.count()) await foot.getByRole('button', { name: 'Devices' }).click()
  else {
    await page.locator('#more').click()
    await page.locator('#devices-item').click()
  }
  await expect(page.locator('[data-modal="devices"]')).toBeVisible()
}

