import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// Projects (projects/ProjectsUI.jsx; Alex, 2026-12-19, as T3 Code's sidebar),
// against a stand-in of the hub's /api/projects and thread.set {projectId}:
// a project's chats under its heading, a new project, a chat moved into it,
// a new chat started in it with +, folding remembered, the chat's project by
// its title.

const T0 = Date.now()
const side = (page) => page.locator('#side')
const group = (page, name) => side(page).getByRole('region', { name: `Project ${name}` })
const row = (page, name) => side(page).locator('.nav-card', { hasText: name })

async function projectsHub(page, projects) {
  const state = { projects: projects.map((p) => ({ ...p })), posts: [], deletes: [] }
  await page.route('**/api/projects', async (route) => {
    const req = route.request()
    if (req.method() === 'GET') return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(state.projects) })
    const body = req.postDataJSON()
    state.posts.push(body)
    const p = { id: `p${state.projects.length + 1}`, name: body.name, brief: body.brief, rev: 1, createdAt: T0, updatedAt: T0 }
    state.projects.push(p)
    return route.fulfill({ status: 201, contentType: 'application/json', body: JSON.stringify(p) })
  })
  await page.route('**/api/projects/*', async (route) => {
    const req = route.request()
    const id = decodeURIComponent(new URL(req.url()).pathname.split('/').pop())
    if (req.method() === 'DELETE') {
      state.deletes.push(id)
      state.projects = state.projects.filter((p) => p.id !== id)
      return route.fulfill({ status: 204 })
    }
    return route.fallback()
  })
  return state
}

test('projects group chats; a new project, a chat moved into it, + starts a chat in it; folding is remembered', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const projects = await projectsHub(page, [{ id: 'p1', name: 'Research', brief: 'Find winners.', rev: 1, createdAt: T0, updatedAt: T0 }])
  const hub = await liveHub(page, {
    threads: [
      { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a', status: 'running' }), projectId: 'p1', machineName: 'hub', updatedAt: T0 - 60_000 },
      { ...threadOf({ id: 't_b', name: 'Bravo', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 - 120_000 },
    ],
  })
  await page.goto('/')

  // Folders start closed (Alex: all open was too much); the heading opens one.
  await expect(group(page, 'Research').locator('.nav-card')).toHaveCount(0)
  // A closed folder still says what its chats do: Alpha is working.
  await expect(group(page, 'Research').locator('.nav-project-status [data-status="working"]')).toContainText('Working')
  await group(page, 'Research').locator('.nav-project-head').click()

  // Alpha under Research; Bravo outside any project.
  await expect(group(page, 'Research').locator('.nav-card', { hasText: 'Alpha' })).toBeVisible()
  await expect(group(page, 'Research').locator('.nav-card', { hasText: 'Bravo' })).toHaveCount(0)
  await expect(row(page, 'Bravo')).toBeVisible()

  // A new project is made like a chat: its name and where its lead runs,
  // no brief; its lead chat starts in it and opens.
  await side(page).getByRole('button', { name: 'New project' }).click()
  const sheet = page.getByRole('dialog', { name: 'New project' })
  await expect(sheet.getByRole('textbox', { name: /Brief/ })).toHaveCount(0)
  await sheet.getByRole('textbox', { name: 'Project name' }).fill('Boxly')
  await sheet.getByRole('button', { name: /^hub/ }).click()
  await expect(sheet).toHaveCount(0)
  expect(projects.posts).toEqual([{ name: 'Boxly' }])
  await expect.poll(() => hub.creates.map((c) => [c.name, c.projectId, c.projectLead])).toEqual([['Boxly', 'p2', true]])
  await expect(group(page, 'Boxly').locator('.nav-card', { hasText: 'Boxly' }).locator('.nav-project-lead')).toHaveText('Lead')
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_new1"] .chat-head-project')).toHaveText('Lead · Boxly')

  // Bravo moved into Boxly from its menu.
  await row(page, 'Bravo').click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Move to project…' }).click()
  await page.getByRole('dialog', { name: /Move “Bravo”/ }).getByRole('button', { name: 'Boxly' }).click()
  await expect.poll(() => hub.commands.filter((c) => c.type === 'thread.set').map((c) => [c.threadId, c.projectId])).toEqual([['t_b', 'p2']])
  hub.patch('t_b', { projectId: 'p2' })
  await expect(group(page, 'Boxly').locator('.nav-card', { hasText: 'Bravo' })).toBeVisible()

  // + in Boxly starts a member chat there (one machine: at once), listed after its lead.
  await group(page, 'Boxly').getByRole('button', { name: 'New chat in Boxly' }).click()
  await expect.poll(() => hub.creates.map((c) => [c.projectId, Boolean(c.projectLead)])).toEqual([
    ['p2', true],
    ['p2', false],
  ])
  await expect(group(page, 'Boxly').locator('.nav-card').first()).toContainText('Lead')

  // Even with a lead, the whole heading opens and closes the folder (Alex:
  // no chevron); the lead is opened from its row like any chat.
  projects.projects.find((p) => p.id === 'p2').leadId = 't_new1'
  await page.evaluate(() => window.dispatchEvent(new Event('papaya:projects')))
  await expect(group(page, 'Boxly').locator('.nav-chevron')).toHaveCount(0)
  await group(page, 'Boxly').locator('.nav-project-head').click()
  await expect(group(page, 'Boxly').locator('.nav-card')).toHaveCount(0)
  await group(page, 'Boxly').locator('.nav-project-head').click()
  await expect(group(page, 'Boxly').locator('.nav-card').first()).toContainText('Lead')

  // The open chat shows its project by its title.
  await row(page, 'Alpha').click()
  await expect(page.locator('.chat-host[data-chat-tab-id="chat:t_a"] .chat-head-project')).toHaveText('Research')

  // Folding Research hides its chats, and stays folded after a reload.
  await group(page, 'Research').getByRole('button', { name: /Research/ }).first().click()
  await expect(group(page, 'Research').locator('.nav-card')).toHaveCount(0)
  await page.reload()
  await expect(group(page, 'Research')).toBeVisible()
  await expect(group(page, 'Research').locator('.nav-card')).toHaveCount(0)
})

test('with no project yet, a chat moves into a new one from its own menu (Alex: the phone had no way)', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const projects = await projectsHub(page, [])
  const hub = await liveHub(page, {
    threads: [{ ...threadOf({ id: 't_b', name: 'Bravo', machine: 'node:a' }), machineName: 'hub', updatedAt: T0 - 60_000 }],
  })
  await page.goto('/')
  // The row's menu offers it even with no project.
  await row(page, 'Bravo').click({ button: 'right' })
  await expect(page.getByRole('menuitem', { name: 'Move to project…' })).toBeVisible()
  await page.keyboard.press('Escape')
  // And the open chat's own menu, by its goal.
  await row(page, 'Bravo').click()
  await page.locator('.chat-host[data-chat-tab-id="chat:t_b"]').getByRole('button', { name: 'More options' }).click()
  await page.getByRole('menuitem', { name: 'Move to project…' }).click()
  const sheet = page.getByRole('dialog', { name: /Move “Bravo”/ })
  // The name starts as the chat's; the chat leads the project it is made from.
  await expect(sheet.getByRole('textbox', { name: 'New project name' })).toHaveValue('Bravo')
  await expect(sheet).toContainText('“Bravo” moves into it as its lead.')
  await sheet.getByRole('textbox', { name: 'New project name' }).fill('Boxly')
  await sheet.getByRole('button', { name: 'Create' }).click()
  await expect.poll(() => projects.posts).toEqual([{ name: 'Boxly' }])
  await expect
    .poll(() => hub.commands.filter((c) => c.type === 'thread.set').map((c) => [c.threadId, c.projectId ?? null, c.projectLead ?? null]))
    .toEqual([
      ['t_b', 'p1', null],
      ['t_b', null, true],
    ])
  await expect(sheet).toHaveCount(0)
})

test('a lead that cannot start takes its new project back', async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  const projects = await projectsHub(page, [])
  const hub = await liveHub(page, { threads: [], createAnswers: [{ status: 409, body: { error: 'that project already has a lead' } }] })
  await page.goto('/')
  await side(page).getByRole('button', { name: 'New project' }).click()
  const sheet = page.getByRole('dialog', { name: 'New project' })
  await sheet.getByRole('textbox', { name: 'Project name' }).fill('Trading')
  await sheet.getByRole('textbox', { name: 'Project name' }).press('Enter')
  await expect(sheet.getByRole('alert')).toContainText(/already has a lead/i)
  expect(hub.creates.map((c) => c.projectLead)).toEqual([true])
  await expect.poll(() => projects.deletes).toEqual(['p1'])
})

test("a project's lead is switched: from a chat's menu, and to a new lead chat", async ({ page }) => {
  await page.goto('/healthz')
  await page.evaluate(() => localStorage.clear())
  await projectsHub(page, [{ id: 'p1', name: 'Research', brief: 'Find winners.', briefBy: 'Alpha', leadId: 't_a', rev: 1, createdAt: T0, updatedAt: T0 }])
  const hub = await liveHub(page, {
    threads: [
      { ...threadOf({ id: 't_a', name: 'Alpha', machine: 'node:a' }), projectId: 'p1', projectLead: true, machineName: 'hub', updatedAt: T0 - 60_000 },
      { ...threadOf({ id: 't_b', name: 'Bravo', machine: 'node:a' }), projectId: 'p1', machineName: 'hub', updatedAt: T0 - 30_000 },
    ],
  })
  await page.goto('/')
  const leads = () => hub.commands.filter((c) => c.type === 'thread.set' && 'projectLead' in c).map((c) => [c.threadId, c.projectLead])
  await group(page, 'Research').locator('.nav-project-head').click()
  // Alpha leads, listed first; Bravo is made the lead from its menu: Alpha stops, then Bravo starts.
  await expect(group(page, 'Research').locator('.nav-card').first()).toContainText('Lead')
  await row(page, 'Bravo').click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Make project lead' }).click()
  await expect.poll(leads).toEqual([
    ['t_a', false],
    ['t_b', true],
  ])
  hub.patch('t_a', { projectLead: false })
  hub.patch('t_b', { projectLead: true })
  await expect(row(page, 'Bravo').locator('.nav-project-lead')).toHaveText('Lead')
  // The project's menu: Change lead… → New lead chat…: Bravo stops, a new lead chat starts in Research.
  await group(page, 'Research').getByRole('button', { name: 'More for Research' }).click()
  await page.getByRole('menuitem', { name: 'Change lead…' }).click()
  const sheet = page.getByRole('dialog', { name: /Lead of “Research”/ })
  await expect(sheet.getByRole('button', { name: /Bravo/ })).toContainText('lead')
  await sheet.getByRole('button', { name: 'New lead chat…' }).click()
  const dlg = page.getByRole('dialog', { name: 'New lead for Research' })
  await dlg.getByRole('button', { name: /^hub/ }).click()
  await expect.poll(() => hub.creates.map((c) => [c.projectId, c.projectLead])).toEqual([['p1', true]])
  expect(leads().slice(2)).toEqual([['t_b', false]])
})

for (const width of [1280, 390]) {
  test('settling a project moves the folder and all chats together and restores them at ' + width, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 })
    await page.goto('/healthz')
    await page.evaluate(() => localStorage.clear())
    await projectsHub(page, [{ id: 'p1', name: 'Research', leadId: 't_a' }])
    const hub = await liveHub(page, { threads: ['Alpha', 'Beta', 'Other'].map((name, i) => ({
      ...threadOf({ id: ['t_a', 't_b', 't_c'][i], name, machine: 'node:a' }),
      projectId: i < 2 ? 'p1' : '', projectLead: i === 0, updatedAt: T0 - i,
    })) })
    await page.goto('/')
    const folder = page.locator('[data-project="p1"] .nav-project-head:visible')
    await folder.click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'Settle project', exact: true }).click()
    await expect.poll(() => hub.threads.map((t) => !!t.settledAt)).toEqual([true, true, false])
    await expect(folder).toHaveCount(0)
    const shelf = page.locator('[data-shelf="settled"]:visible')
    await shelf.locator('button').first().click()
    await expect(shelf.locator('.nav-project-head')).toBeVisible()
    await folder.click()
    await expect(shelf.locator('.nav-project-chats')).toContainText('Alpha')
    await expect(shelf.locator('.nav-project-chats')).toContainText('Beta')
    await folder.click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'Unsettle project' }).click()
    await expect.poll(() => hub.threads.map((t) => !!t.settledAt)).toEqual([false, false, false])
    await expect(shelf).toHaveCount(0)
    await expect(folder).toBeVisible()
  })
}
