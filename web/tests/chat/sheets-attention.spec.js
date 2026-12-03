import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Sol's SHOULDs on 54fc9b6:
// - sidebar attention stays in view: a pending approval or input alongside a
//   reconnect; a quarantine until the hub clears it (also after the chat was
//   opened); paused vs another device and queued vs unsent, in touch and
//   accessible text; desktop and phone, an unopened thread among them;
// - the sheets are truly modal: the page behind is inert, focus cannot leave
//   (Tab, Shift+Tab, a script), an approval behind it gets no answer, a
//   cancelled drag does not dismiss, the opener gets focus back;
// - themes: a theme change while a phone sheet is open keeps its focus; a
//   cold load and a reconnect take typing at once.

const T0 = Date.now()
const approvalPayload = { requestId: 'p_1', kind: 'command', title: 'Run a command', detail: 'php artisan migrate --force', options: [{ id: 'allow', label: 'Allow' }, { id: 'deny', label: 'Deny' }] }
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a', status: 'waiting' }), pendingKind: 'approval', machineName: 'devbox', updatedAt: T0 - 10_000 },
  { ...threadOf({ id: 't_b', name: 'Beta', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 20_000 },
  { ...threadOf({ id: 't_c', name: 'Gamma', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0 - 30_000 },
]
const items = [
  { id: 'u1', threadId: 't_a', runId: 'r_1', pos: 1, type: 'user_message', status: 'completed', payload: { text: 'Migrate the database.' }, updatedAt: T0 - 90_000 },
  { id: 'ap1', threadId: 't_a', runId: 'r_1', pos: 2, type: 'approval', status: 'waiting', payload: approvalPayload, updatedAt: T0 - 60_000 },
]
const approval = { id: 'p_1', threadId: 't_a', runId: 'r_1', itemId: 'ap1', kind: 'command', status: 'pending', payload: approvalPayload, createdAt: T0 - 60_000 }

async function setup(page) {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const hub = await liveHub(page, { threads: threads() })
  hub.items.set('t_a', items)
  hub.requests.set('t_a', [approval])
  hub.runs.set('t_a', [{ id: 'r_1', status: 'running', startedAt: T0 - 95_000 }])
  return hub
}
const responses = (hub) => hub.commands.filter((c) => c.type === 'request.respond')

for (const [kind, size, rowSel, open] of [
  ['phone', { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true }, '#side .ph-row', (page, name) => page.locator('#side .ph-row', { hasText: name }).tap()],
  ['desktop', { viewport: { width: 1280, height: 820 } }, '#side .nav-card', (page, name) => page.locator('#side .nav-card', { hasText: name }).click()],
]) {
  test.describe(kind, () => {
    test.use(size)

    test('attention through a reconnect, a quarantine kept after opening, paused vs another device, queued vs unsent, in visible and spoken text', async ({ page }) => {
      const hub = await setup(page)
      await page.goto('/')
      const row = (name) => page.locator(rowSel, { hasText: name })
      const said = (name) => row(name).getAttribute('aria-label')
      await expect(row('Alpha')).toContainText('Approval')
      // Reconnecting: the pending approval stays beside it, seen and said.
      hub.hold()
      await expect(row('Alpha')).toContainText('Reconnecting', { timeout: 8000 })
      await expect(row('Alpha')).toContainText('· Approval')
      expect(await said('Alpha')).toMatch(/Reconnecting, Approval\..*waiting for approval/)
      hub.release()
      await expect(row('Alpha')).not.toContainText('Reconnecting', { timeout: 10_000 })
      await expect(row('Alpha')).toContainText('Approval')
      // Paused vs another device, on the row itself.
      hub.sendHello({ approveHere: false, approval: 'paused' })
      await expect(row('Alpha')).toContainText('· paused')
      expect(await said('Alpha')).toMatch(/Approval, paused/)
      hub.sendHello({ approval: 'other_device' })
      await expect(row('Alpha')).toContainText('· other device')
      // Queued vs unsent; Gamma was never opened.
      hub.patch('t_b', { status: 'running', queuedCount: 2, activeRunStartedAt: Date.now() - 5000 })
      await expect(row('Beta')).toContainText('· 2 queued')
      expect(await said('Beta')).toMatch(/2 queued/)
      hub.patch('t_c', { attention: { kind: 'not_sent', text: 'A message was not sent.' } })
      await expect(row('Gamma')).toContainText('Not sent')
      // A quarantine stays after the chat is opened, until the hub clears it.
      hub.patch('t_b', { status: 'idle', queuedCount: undefined, activeRunStartedAt: undefined, attention: { kind: 'quarantined', text: 'The machine is quarantined until an admin verifies it.' } })
      await expect(row('Beta')).toContainText('Quarantined')
      await open(page, 'Beta')
      await expect(page.locator('.chat-host[data-active="true"] .chat-header')).toContainText('Beta')
      if (kind === 'phone') await page.locator('.chat-host[data-active="true"]').getByRole('button', { name: 'Back to chats' }).tap()
      await expect(row('Beta')).toContainText('Quarantined')
      hub.patch('t_b', { attention: undefined })
      await expect(row('Beta')).not.toContainText('Quarantined')
      expect(responses(hub)).toHaveLength(0)
    })
  })
}

test.describe('phone sheets', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('the chat settings sheet is modal: the page inert, focus kept in, no answer to the approval behind it, a cancelled drag stays, the opener gets focus back', async ({ page }) => {
    const hub = await setup(page)
    await page.goto('/')
    await page.locator('#side .ph-row', { hasText: 'Alpha' }).tap()
    const opener = page.locator('.chat-host[data-active="true"] .chat-model-btn')
    await opener.tap()
    const sheet = page.getByRole('dialog', { name: 'Chat settings' })
    await expect(sheet).toBeVisible()
    // Everything outside the sheet is inert.
    expect(await page.evaluate(() => [...document.body.children].filter((e) => !e.contains(document.querySelector('.sheet')) && e.tagName !== 'SCRIPT').every((e) => e.inert))).toBe(true)
    const inside = () => page.evaluate(() => !!document.activeElement?.closest('.sheet'))
    for (let i = 0; i < 12; i++) {
      await page.keyboard.press('Tab')
      expect(await inside()).toBe(true)
    }
    for (let i = 0; i < 5; i++) {
      await page.keyboard.press('Shift+Tab')
      expect(await inside()).toBe(true)
    }
    // A script (or a hardware key) cannot put focus behind it.
    await page.evaluate(() => document.querySelector('.chat-host[data-active="true"] .chat-input')?.focus())
    expect(await inside()).toBe(true)
    // The approval behind it: no key answers it while the sheet is open.
    await page.evaluate(() => document.activeElement.blur())
    for (const key of ['Enter', 'Escape']) await page.keyboard.press(key)
    expect(responses(hub)).toHaveLength(0)
    // Escape closed it; open again for the drag.
    await opener.tap()
    await expect(sheet).toBeVisible()
    // A drag the system cancels does not dismiss.
    const box = await page.locator('.sheet-handle').boundingBox()
    await page.locator('.sheet-handle').evaluate((el, b) => {
      const at = (type, y) => el.dispatchEvent(new PointerEvent(type, { pointerId: 7, clientX: b.x + 20, clientY: y, bubbles: true }))
      at('pointerdown', b.y + 10)
      at('pointermove', b.y + 300)
      at('pointercancel', b.y + 300)
    }, box)
    await page.waitForTimeout(300)
    await expect(sheet).toBeVisible()
    // Done: closed, the page usable again, focus back on the opener.
    await sheet.getByRole('button', { name: 'Done' }).tap()
    await expect(sheet).toHaveCount(0)
    expect(await page.evaluate(() => [...document.body.children].some((e) => e.inert && e.contains(document.querySelector('.chat-host[data-active="true"]'))))).toBe(false)
    expect(await opener.evaluate((el) => el === document.activeElement)).toBe(true)
    expect(responses(hub)).toHaveLength(0)
  })

  test('a theme change while a sheet is open keeps its focus; a cold load and a reconnect take typing at once', async ({ page }) => {
    const hub = await setup(page)
    await page.goto('/')
    // Cold load: typing in the chat right away is taken.
    await page.locator('#side .ph-row', { hasText: 'Beta' }).tap()
    const input = page.locator('.chat-host[data-active="true"] .chat-input')
    await input.focus()
    await page.keyboard.type('first words')
    await expect(input).toHaveValue('first words')
    // A reconnect: typing during and right after it is taken.
    hub.hold()
    await page.keyboard.type(' during')
    hub.release()
    await page.keyboard.type(' after')
    await expect(input).toHaveValue('first words during after')
    // A theme change while the settings sheet is open: focus stays where it was.
    await page.locator('.chat-host[data-active="true"] .chat-model-btn').tap()
    const sheet = page.getByRole('dialog', { name: 'Chat settings' })
    await expect(sheet).toBeVisible()
    await page.keyboard.press('Tab')
    await page.keyboard.press('Tab')
    const before = await page.evaluate(() => document.activeElement?.textContent ?? '')
    try {
      await page.evaluate(() => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'koi-pond' }) }))
      await expect.poll(() => page.evaluate(() => document.documentElement.dataset.backdrop ?? null), { timeout: 10_000 }).toBe('on')
      await page.waitForTimeout(500)
      await expect(sheet).toBeVisible()
      expect(await page.evaluate(() => !!document.activeElement?.closest('.sheet'))).toBe(true)
      expect(await page.evaluate(() => document.activeElement?.textContent ?? '')).toBe(before)
    } finally {
      await page.evaluate(() => fetch('/api/themes/active', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'default' }) }))
    }
  })
})
