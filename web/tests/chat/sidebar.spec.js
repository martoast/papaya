import { test, expect } from '@playwright/test'

// Package U6: the sidebar against 11-sidebar.json (shell, two threads with
// content, then Echo finishing unseen and the queue task resuming).

const open = (page, extra = '') => page.goto(`/?chat-fixture=11-sidebar&chat-realtime=0${extra}`)
const side = (page) => page.locator('.chat-side')
const row = (page, text) => side(page).locator('.chat-side-row', { hasText: text })

test('agents first, then tasks by machine; status in words and colour; settled behind a row', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await open(page)
  await expect(row(page, 'Robin')).toBeVisible()
  const names = await side(page).locator('.chat-side-name').evaluateAll((els) => els.map((e) => e.textContent.replace(/ · .*/, '')))
  expect(names.slice(0, 3)).toEqual(['Atlas', 'Echo', 'Robin'])
  expect(await side(page).locator('.chat-side-machine-head').allTextContents()).toEqual(['hub', 'laptop'])
  // The words, not only a colour, for rows that need the person.
  await expect(row(page, 'Atlas').locator('.chat-side-label')).toHaveText('Needs approval · offline')
  await expect(row(page, 'Profile the scrubber').locator('.chat-side-label')).toHaveText('Needs an answer')
  await expect(row(page, 'Bump PHP').locator('.chat-side-label')).toHaveText('Failed')
  // Settled tasks are hidden until asked for, and can be hidden again.
  await expect(row(page, 'Old cleanup')).toHaveCount(0)
  await side(page).getByRole('button', { name: 'Show settled (1)' }).click()
  await expect(row(page, 'Old cleanup')).toBeVisible()
  await side(page).getByRole('button', { name: 'Hide settled' }).click()
  await expect(row(page, 'Old cleanup')).toHaveCount(0)
})

test('working and read rows recede to 70%; rows that need the person stay at full strength', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await open(page)
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.finished)).toBe(true)
  const opacity = (text) => row(page, text).evaluate((el) => getComputedStyle(el).opacity)
  expect(await opacity('Rename the export job')).toBe('0.7') // idle, read
  expect(await opacity('Why is the queue slow')).toBe('0.7') // working again
  expect(await opacity('Atlas')).toBe('1') // needs approval
  expect(await opacity('Bump PHP')).toBe('1') // failed
  expect(await opacity('Profile the scrubber')).toBe('1') // needs an answer
  // The shown thread is never receded.
  expect(await opacity('Robin')).toBe('1')
})

test('a result that arrives unseen is unread until the thread is opened', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await open(page)
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.finished)).toBe(true)
  const echo = row(page, 'Echo')
  await expect(echo).toHaveAttribute('data-status', 'unread')
  await expect(echo.locator('.chat-side-label')).toHaveText('New result')
  await echo.click()
  await expect(page.locator('.chat-title')).toHaveText('Echo')
  await expect(page.locator('.chat-md', { hasText: 'Profiling it now.' })).toBeVisible()
  await expect(echo).not.toHaveAttribute('data-status', 'unread')
  // And it stays read after a reload.
  await page.reload()
  await expect(row(page, 'Echo')).toBeVisible()
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.finished)).toBe(true)
  await expect(row(page, 'Echo')).not.toHaveAttribute('data-status', 'unread')
})

test('switching threads: pressing a row subscribes before the click lands; the view animates nothing in its first frames', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await open(page)
  await expect.poll(() => page.evaluate(() => window.papayaChatMock.finished)).toBe(true)
  const echo = row(page, 'Echo')
  const box = await echo.boundingBox()
  // The page's theme reveal (a 1.2 s view transition on load, glass.css) takes
  // pointer events until it ends: press only once the row is under the pointer.
  await expect
    .poll(() => page.evaluate(({ x, y }) => document.elementFromPoint(x, y)?.closest('.chat-side-row')?.textContent ?? '', { x: box.x + 20, y: box.y + 10 }))
    .toContain('Echo')
  await page.mouse.move(box.x + 20, box.y + 10)
  await page.mouse.down()
  await expect
    .poll(() => page.evaluate(() => window.papayaChatMock.received.filter((c) => c.type === 'thread.subscribe' && c.threadId === 't_echo').length))
    .toBe(1)
  await page.mouse.up()
  // The click's own frame and the two after it: nothing arriving animates.
  const counts = await page.evaluate(
    () =>
      new Promise((resolve) => {
        const c = []
        const sample = () => c.push(document.querySelectorAll('.chat-row-new, .chat-block-new').length)
        sample()
        requestAnimationFrame(() => {
          sample()
          requestAnimationFrame(() => {
            sample()
            resolve(c)
          })
        })
      }),
  )
  expect(counts).toEqual([0, 0, 0])
  await expect(page.locator('.chat-title')).toHaveText('Echo')
  // The thread was subscribed once: the click took over the press's hold.
  expect(await page.evaluate(() => window.papayaChatMock.received.filter((c) => c.type === 'thread.subscribe' && c.threadId === 't_echo').length)).toBe(1)
})

test('the new-chat screen lists the machines a chat can start on, the rest last with why; Esc closes it and focus returns to New', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.route('**/api/hosts', (route) =>
    route.fulfill({
      contentType: 'application/json',
      body: JSON.stringify([
        { name: 'hub', user: 'dev', online: true, known: true },
        { name: 'workstation', user: 'dev', online: false, known: true },
        { name: 'laptop', user: '', online: true, known: true },
      ]),
    }),
  )
  await open(page)
  const newBtn = side(page).getByRole('button', { name: 'New', exact: true })
  await newBtn.click()
  const machines = page.locator('.chat-new-machine')
  await expect(machines).toHaveText([/^hub/, /^workstation\s*offline/, /^laptop\s*no account set up/])
  await expect(machines.nth(0)).toBeFocused()
  await expect(machines.nth(1)).toBeDisabled()
  await expect(machines.nth(2)).toBeDisabled()
  await page.keyboard.press('Escape')
  await expect(page.locator('.chat-new')).toHaveCount(0)
  await expect(newBtn).toBeFocused()
  await expect(page.locator('.chat-title')).toHaveText('Robin')
})
  await open(page)
  const newBtn = side(page).getByRole('button', { name: 'New', exact: true })
  await newBtn.click()
  await expect(page.locator('#chat-new-title')).toBeFocused()
  const machines = page.locator('.chat-new-machine')
  await expect(machines).toHaveCount(3)
  await expect(machines.nth(0)).toContainText('claude 2.1.334')
  await expect(machines.nth(1)).toContainText('offline')
  await page.keyboard.press('Escape')
  await expect(page.locator('.chat-new')).toHaveCount(0)
  await expect(newBtn).toBeFocused()
  await expect(page.locator('.chat-title')).toHaveText('Robin')
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  test('the thread pushes over the sidebar and goes back; rows are 44 px', async ({ page }) => {
    await open(page)
    await expect(page.locator('.chat-title')).toHaveText('Robin')
    await expect(side(page)).toHaveCount(0)
    await page.getByRole('button', { name: 'Back to chats' }).tap()
    await expect(side(page)).toBeVisible()
    const heights = await side(page).locator('.chat-side-row').evaluateAll((els) => els.map((e) => e.getBoundingClientRect().height))
    expect(Math.min(...heights)).toBeGreaterThanOrEqual(44)
    await row(page, 'Echo').tap()
    await expect(page.locator('.chat-title')).toHaveText('Echo')
    expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
  })
})
