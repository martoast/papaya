import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

// The sidebar's row menu (RowActions.jsx; 17-layout.md 17.3), against the
// stand-in of the hub's thread.settle / thread.unsettle and DELETE
// /api/threads/{id} (chat-core-b11 shapes): by mouse, keyboard and touch;
// delete asks in place and closes the open chat; settle offers Undo; a
// refused settle says the hub's words; terminal rows rename and close, and
// "New terminal" opens the terminal dialog.

const T0 = Date.now()
const threads = () => [
  { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 - 60_000 },
  { ...threadOf({ id: 't_b', name: 'Bravo', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 - 120_000 },
  { ...threadOf({ id: 't_c', name: 'Charlie', machine: 'node:a', status: 'running' }), machineName: 'hub', updatedAt: T0 - 180_000 },
]
const row = (page, name) => page.locator('#side .nav-card', { hasText: name })
const menu = (page) => page.getByRole('menu')

async function clean(page) {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
  })
}
test.beforeEach(async ({ page }) => clean(page))

test('mouse: right-click opens the menu; Rename in place; Delete asks once, Cancel is the default, and the open chat closes for the next', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads() })
  await page.goto('/')
  await row(page, 'Alpha').click()
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toBeVisible()

  await row(page, 'Alpha').click({ button: 'right' })
  await expect(menu(page).getByRole('menuitem')).toHaveText(['Terminal', 'Rename', 'Settle', 'Mark unread', 'Delete'])
  await expect(menu(page).getByRole('menuitem').first()).toBeFocused()
  await menu(page).getByRole('menuitem', { name: 'Rename' }).click()
  await page.getByRole('textbox', { name: 'New name for Alpha' }).fill('Alpha two')
  await page.keyboard.press('Enter')
  await expect(row(page, 'Alpha two')).toBeVisible()
  expect(hub.commands.filter((c) => c.type === 'thread.set').map((c) => [c.threadId, c.name])).toEqual([['t_a', 'Alpha two']])

  // The "more" button shows on hover and opens the same menu.
  await row(page, 'Alpha two').hover()
  await page.getByRole('button', { name: 'More for Alpha two' }).click()
  await menu(page).getByRole('menuitem', { name: 'Delete' }).click()
  const confirm = page.getByRole('alertdialog')
  await expect(confirm).toContainText('Delete this chat? Its history is removed. Files the agent wrote stay.')
  await expect(confirm.getByRole('button', { name: 'Cancel' })).toBeFocused()
  await page.keyboard.press('Enter') // the default is Cancel
  await expect(confirm).toHaveCount(0)
  expect(hub.deletes).toEqual([])

  await row(page, 'Alpha two').click({ button: 'right' })
  await menu(page).getByRole('menuitem', { name: 'Delete' }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Delete' }).click()
  await expect(row(page, 'Alpha two')).toHaveCount(0)
  expect(hub.deletes).toEqual(['t_a'])
  // The open chat closed; the next one is shown.
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toHaveCount(0)
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toBeVisible()
  await expect(row(page, 'Bravo')).toHaveAttribute('aria-current', 'page')
  await expect(page.locator('#side .nav-notice')).toContainText('Deleted “Alpha two”.')
})

test('keyboard: arrows move, Enter opens, Shift+F10 opens the menu, Delete asks, Escape cancels', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads() })
  await page.goto('/')
  await row(page, 'Alpha').focus()
  await page.keyboard.press('ArrowDown')
  await expect(row(page, 'Bravo')).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toBeVisible()
  await row(page, 'Bravo').focus()
  await page.keyboard.press('Shift+F10')
  await expect(menu(page)).toBeVisible()
  await page.keyboard.press('ArrowDown')
  await expect(menu(page).getByRole('menuitem', { name: 'Rename' })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(menu(page)).toHaveCount(0)
  await row(page, 'Bravo').focus()
  await page.keyboard.press('Delete')
  await expect(page.getByRole('alertdialog')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  await expect(row(page, 'Bravo')).toBeFocused()
  expect(hub.deletes).toEqual([])
})

test('settle moves the row to Settled and Undo brings it back; a refused settle says the hub\'s words', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads() })
  await page.goto('/')
  await row(page, 'Bravo').click({ button: 'right' })
  await menu(page).getByRole('menuitem', { name: 'Settle' }).click()
  await expect(row(page, 'Bravo')).toHaveCount(0)
  const settled = page.locator('#side [data-shelf="settled"]')
  await expect(settled.locator('.nav-shelf-head')).toContainText('1')
  const notice = page.locator('#side .nav-notice')
  await expect(notice).toContainText('Settled “Bravo”.')
  await notice.getByRole('button', { name: 'Undo' }).click()
  await expect(row(page, 'Bravo')).toBeVisible()
  await expect(settled).toHaveCount(0)
  expect(hub.commands.filter((c) => c.type.startsWith('thread.') && c.type !== 'thread.set').map((c) => [c.type, c.threadId])).toEqual([
    ['thread.settle', 't_b'],
    ['thread.unsettle', 't_b'],
  ])

  // Charlie is working: the hub refuses.
  await page.locator('#side [data-shelf="working"] .nav-shelf-head').click()
  await page.locator('#side .nav-slim', { hasText: 'Charlie' }).click({ button: 'right' })
  await menu(page).getByRole('menuitem', { name: 'Settle' }).click()
  await expect(notice).toContainText('Could not settle it: stop it first')
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true })

  test('touch: the more button is always there at 44 px; a swipe left offers Settle and Delete', async ({ page }) => {
    const hub = await liveHub(page, { threads: threads() })
    await page.goto('/')
    const more = page.getByRole('button', { name: 'More for Alpha' })
    await expect(more).toBeVisible()
    const box = await more.boundingBox()
    expect(box.width).toBeGreaterThanOrEqual(44)
    expect(box.height).toBeGreaterThanOrEqual(44)
    await more.tap()
    await expect(menu(page).getByRole('menuitem', { name: 'Delete' })).toBeVisible()
    for (const item of await menu(page).getByRole('menuitem').all()) expect((await item.boundingBox()).height).toBeGreaterThanOrEqual(44)
    await page.locator('#side .nav-head').tap()
    await expect(menu(page)).toHaveCount(0)

    // Swipe left on Bravo.
    const r = await row(page, 'Bravo').boundingBox()
    const y = r.y + r.height / 2
    await row(page, 'Bravo').dispatchEvent('pointerdown', { pointerType: 'touch', clientX: r.x + r.width - 20, clientY: y, isPrimary: true })
    await row(page, 'Bravo').dispatchEvent('pointermove', { pointerType: 'touch', clientX: r.x + r.width - 120, clientY: y + 2, isPrimary: true })
    await row(page, 'Bravo').dispatchEvent('pointerup', { pointerType: 'touch', clientX: r.x + r.width - 120, clientY: y + 2, isPrimary: true })
    const swipe = page.locator('#side .nav-swipe')
    await expect(swipe.getByRole('button')).toHaveText(['Settle', 'Delete'])
    await swipe.getByRole('button', { name: 'Delete' }).tap()
    await page.getByRole('alertdialog').getByRole('button', { name: 'Delete' }).tap()
    await expect(row(page, 'Bravo')).toHaveCount(0)
    expect(hub.deletes).toEqual(['t_b'])
  })
})

test('terminals: New terminal opens the terminal dialog; a terminal row renames and closes from its menu; Terminal opens a chat\'s drawer', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads(), hosts: [{ name: 'devbox-1', fqdn: '', user: 'tester', online: true, known: true }] })
  await page.goto('/')
  const shelf = page.locator('#side [data-shelf="terminals"]')
  await shelf.getByRole('button', { name: 'New terminal' }).click()
  await expect(page.locator('[data-modal="new-session"]')).toBeVisible()
  await page.selectOption('#modal-host', 'devbox-1')
  await page.click('[data-act="connect"]')
  const term = shelf.locator('.nav-slim[data-state]')
  await expect(term).toHaveCount(1)
  await expect(page.locator('.term-host[data-active="true"]')).toBeVisible()

  await term.click({ button: 'right' })
  await expect(menu(page).getByRole('menuitem')).toHaveText(['Rename', 'Close'])
  await menu(page).getByRole('menuitem', { name: 'Rename' }).click()
  await page.getByRole('textbox', { name: /^New name for / }).fill('logs')
  await page.keyboard.press('Enter')
  await expect(term).toContainText('logs')
  await term.click({ button: 'right' })
  await menu(page).getByRole('menuitem', { name: 'Close' }).click()
  await expect(term).toHaveCount(0)

  // A chat's Terminal: its drawer opens.
  await row(page, 'Alpha').click({ button: 'right' })
  await menu(page).getByRole('menuitem', { name: 'Terminal' }).click()
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"] .chat-pane-term')).toBeVisible()
  expect(hub.sessionCalls.filter(([m, b]) => m === 'POST' && b.thread).map(([, b]) => b.thread)).toEqual(['t_a'])
})

test('a deletion the hub accepted but has not finished (202): the row stays, muted, in the hub\'s words (attention kind deleting), not openable; it goes when the hub finishes', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads(), deleteAccepted: true })
  await page.goto('/')
  await row(page, 'Alpha').click()
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toBeVisible()
  await row(page, 'Alpha').click({ button: 'right' })
  await menu(page).getByRole('menuitem', { name: 'Delete' }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Delete' }).click()
  expect(hub.deletes).toEqual(['t_a'])
  const gone = page.locator('#side .nav-card[data-status="deleting"]')
  await expect(gone).toHaveCount(1)
  await expect(gone).toContainText('Alpha')
  await expect(gone).toContainText('Deleting: waiting for hub')
  await expect(gone).toHaveAttribute('aria-disabled', 'true')
  await expect(page.locator('#side .nav-notice')).toContainText('Deleting “Alpha” · waiting for hub.')
  // Its view closed for the next chat; a click does not open it; no menu.
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toHaveCount(0)
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_b"]')).toBeVisible()
  await gone.click({ force: true })
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'More for Alpha' })).toHaveCount(0)
  // After a reload the shell's marker (attention kind deleting) keeps it muted, in the hub's words.
  await page.reload()
  await expect(page.locator('#side .nav-card[data-status="deleting"]')).toContainText('Deleting: waiting for hub')
  // The hub finishes: the row goes.
  hub.finishDelete('t_a')
  await expect(page.locator('#side .nav-card[data-status="deleting"]')).toHaveCount(0)
  await expect(row(page, 'Alpha')).toHaveCount(0)
})

test('the chat\'s terminal off (capabilities.linkedTerminal absent): no Terminal in the row menu or the header, the header\'s event opens nothing; New terminal stays', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads(), linkedTerminal: false })
  await page.goto('/')
  await row(page, 'Alpha').click()
  const view = page.locator('.chat-host[data-chat-tab-id="chat:t_a"]')
  await expect(view).toBeVisible()
  await row(page, 'Alpha').click({ button: 'right' })
  await expect(menu(page).getByRole('menuitem')).toHaveText(['Rename', 'Settle', 'Mark unread', 'Delete'])
  await page.keyboard.press('Escape')
  await expect(view.getByRole('button', { name: 'Open terminal' })).toHaveCount(0)
  await view.locator('.chat-shell').dispatchEvent('papaya:chat-terminal')
  await page.waitForTimeout(300)
  await expect(view.locator('.chat-pane-term')).toBeHidden()
  expect(hub.sessionCalls.filter(([m, b]) => m === 'POST' && b.thread)).toEqual([])
  await expect(page.locator('#side [data-shelf="terminals"]').getByRole('button', { name: 'New terminal' })).toBeVisible()
})

test('deleting off on the hub (capabilities.deleteThread absent): no Delete in the menu or the swipe, the Delete key does nothing; Settle stays', async ({ page }) => {
  const { deleteThread, ...hello } = HELLO
  const hub = await liveHub(page, { threads: threads(), hello })
  await page.goto('/')
  await row(page, 'Alpha').click({ button: 'right' })
  await expect(menu(page).getByRole('menuitem')).toHaveText(['Terminal', 'Rename', 'Settle', 'Mark unread'])
  await page.keyboard.press('Escape')
  await row(page, 'Alpha').focus()
  await page.keyboard.press('Delete')
  await page.keyboard.press('Backspace')
  await page.waitForTimeout(300)
  await expect(page.getByRole('alertdialog')).toHaveCount(0)
  expect(hub.deletes).toEqual([])
})

test('a hub that refuses with delete_off: its words, the row stays', async ({ page }) => {
  const hub = await liveHub(page, { threads: threads(), deleteOff: true })
  await page.goto('/')
  await row(page, 'Bravo').click({ button: 'right' })
  await menu(page).getByRole('menuitem', { name: 'Delete' }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Delete' }).click()
  await expect(page.locator('#side .nav-notice')).toContainText('Deleting chats is switched off on this Papaya.')
  await expect(row(page, 'Bravo')).toBeVisible()
  expect(hub.deletes).toEqual(['t_b'])
})

test.describe('phone, deleting off', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true })
  test('a swipe offers Settle only', async ({ page }) => {
    const { deleteThread, ...hello } = HELLO
    await liveHub(page, { threads: threads(), hello })
    await page.goto('/')
    const r = await row(page, 'Bravo').boundingBox()
    const y = r.y + r.height / 2
    await row(page, 'Bravo').dispatchEvent('pointerdown', { pointerType: 'touch', clientX: r.x + r.width - 20, clientY: y, isPrimary: true })
    await row(page, 'Bravo').dispatchEvent('pointermove', { pointerType: 'touch', clientX: r.x + r.width - 120, clientY: y + 2, isPrimary: true })
    await row(page, 'Bravo').dispatchEvent('pointerup', { pointerType: 'touch', clientX: r.x + r.width - 120, clientY: y + 2, isPrimary: true })
    await expect(page.locator('#side .nav-swipe').getByRole('button')).toHaveText(['Settle'])
  })
})
