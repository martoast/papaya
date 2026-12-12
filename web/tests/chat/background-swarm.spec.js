import { test, expect } from '@playwright/test'
import { liveHub, threadOf } from './live-hub.js'

// A swarm (a Workflow of agents) the agent started shows on the line above the
// composer, with its agents counted (Alex, 2026-12-11: a running swarm
// showed nowhere).
test.use({ viewport: { width: 1280, height: 820 } })

test('a running swarm shows above the composer, with its agents', async ({ page }) => {
  const T0 = Date.now()
  const swarm = { id: 'wm4', kind: 'workflow', description: 'fast-unconfirmed-window', startedAt: T0 - 90_000, agents: 3, agentsDone: 2, progress: 'Measure the window' }
  await liveHub(page, { threads: [{ ...threadOf({ id: 't_a', name: 'Trader', machine: 'node:a' }), machineName: 'devbox', updatedAt: T0, background: [swarm] }], linkedTerminal: false })
  await page.goto('/')
  await page.locator('#side .nav-card', { hasText: 'Trader' }).click()
  const line = page.locator('.chat-host[data-active="true"] .chat-bg')
  await expect(line.locator('.chat-bg-text')).toHaveText('Swarm in the background · fast-unconfirmed-window')
  await expect(line.locator('.chat-bg-step')).toHaveText('· 3 agents running, 2 done')
  await line.locator('.chat-bg-line').click()
  await expect(line.locator('.chat-bg-progress')).toHaveText('3 agents running, 2 done · latest: Measure the window')
  await expect(line.getByRole('button', { name: 'Stop fast-unconfirmed-window' })).toBeVisible()
})
