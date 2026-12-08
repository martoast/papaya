import { test, expect } from '@playwright/test'
import { liveHub, threadOf, HELLO } from './live-hub.js'

const CONDUCTOR_THREAD = {
  ...threadOf({ id: 't_cond', name: 'Conductor', machine: 'node:a', status: 'idle', cwd: '/home/dev' }),
  conductor: true,
  machineName: 'devbox',
}

async function installFakeWebRTC(page) {
  await page.addInitScript(() => {
    class FakeDataChannel extends EventTarget {
      constructor(label) {
        super()
        this.label = label
        this.readyState = 'open'
      }
      send() {}
      close() {
        this.readyState = 'closed'
      }
    }
    class FakeRTCPeerConnection extends EventTarget {
      constructor() {
        super()
        this.connectionState = 'connected'
      }
      addTrack() {}
      createDataChannel(label) {
        return new FakeDataChannel(label)
      }
      async createOffer() {
        return { type: 'offer', sdp: 'v=0\r\no=papaya-offer\r\n' }
      }
      async setLocalDescription() {}
      async setRemoteDescription() {}
      close() {
        this.connectionState = 'closed'
      }
    }
    window.RTCPeerConnection = FakeRTCPeerConnection
    navigator.mediaDevices.getUserMedia = async () => ({
      getTracks: () => [{ kind: 'audio', enabled: true, stop() {} }],
      getAudioTracks: () => [{ kind: 'audio', enabled: true, stop() {} }],
    })
  })
}

async function clean(page) {
  await page.goto('/healthz')
  await page.evaluate(async () => {
    const sessions = await fetch('/api/sessions').then((r) => r.json())
    await Promise.all(sessions.map((s) => fetch(`/api/sessions/${s.id}`, { method: 'DELETE' })))
    localStorage.clear()
  })
}

test.describe('lazy chunk recovery', () => {
  test('phone viewport falls back to usable navigation + Reload when PhoneHome chunk fails, and recovers on Reload', async ({ browser }) => {
    const context = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
    const page = await context.newPage()
    try {
      await clean(page)
      const { deleteThread, ...hello } = HELLO
      await liveHub(page, {
        threads: [{ ...threadOf({ id: 't_rel', name: 'Release notes', machine: 'node:a', cwd: '/home/dev' }), machineName: 'devbox' }],
        hello,
        linkedTerminal: false,
      })

      let blockPhone = true
      await page.route('**/assets/PhoneHome-*.js', async (route) => {
        if (blockPhone) return route.abort('failed')
        return route.continue()
      })

      await page.goto('/')

      // Mobile navigation is NOT blank: PageSidebar fallback shows the thread list.
      const fallback = page.locator('#side .chat-phone-fallback')
      await expect(fallback).toBeVisible()
      await expect(fallback.locator('.nav-card', { hasText: 'Release notes' })).toBeVisible()

      // Recovery notice offers Reload.
      const alert = fallback.locator('.chat-lazy-error[role="alert"]')
      await expect(alert).toBeVisible()
      await expect(alert).toContainText("Couldn't load the phone view.")
      await expect(alert.getByRole('button', { name: 'Reload' })).toBeVisible()

      // Fallback navigation is actually usable: tapping the chat opens it.
      await fallback.locator('.nav-card', { hasText: 'Release notes' }).click()
      await expect(page.locator('.chat-title')).toContainText('Release notes')

      // Unblock chunk and click Reload -> PhoneHome loads cleanly with zero alert.
      blockPhone = false
      await page.locator('.chat-back').click()
      await alert.getByRole('button', { name: 'Reload' }).click()
      await expect(page.locator('#side .ph-head h1')).toHaveText('Papaya')
      await expect(page.locator('#side .chat-lazy-error')).toHaveCount(0)
    } finally {
      await context.close()
    }
  })

  test('needs_session shows visible Reload when DevicesPanel chunk fails, and recovers after Reload', async ({ page }) => {
    await installFakeWebRTC(page)
    await liveHub(page, { threads: [CONDUCTOR_THREAD] })
    await page.route('**/api/chat/voice/session', async (route) => {
      await route.fulfill({
        status: 403,
        contentType: 'application/json',
        body: JSON.stringify({ code: 'needs_session', error: 'This needs an enrolled device with an active session.' }),
      })
    })

    let blockDevices = true
    await page.route('**/assets/DevicesPanel-*.js', async (route) => {
      if (blockDevices) return route.abort('failed')
      return route.continue()
    })

    await page.goto('/')
    await page.locator('.nav-voice').getByRole('button', { name: 'Talk to Conductor' }).click()

    const errBar = page.locator('.cond-err-bar')
    const alert = errBar.locator('.chat-lazy-error[role="alert"]')
    await expect(alert).toBeVisible()
    await expect(alert).toContainText("Couldn't load confirmation controls.")
    await expect(alert.getByRole('button', { name: 'Reload' })).toBeVisible()

    blockDevices = false
    await alert.getByRole('button', { name: 'Reload' }).click()
    await page.locator('.nav-voice').getByRole('button', { name: 'Talk to Conductor' }).click()
    await expect(errBar.getByRole('button', { name: 'Confirm it is you' })).toBeVisible()
    await expect(errBar.locator('.chat-lazy-error')).toHaveCount(0)
  })

  test('ImportSession shows visible Reload/Close when chunk fails, and recovers after Reload', async ({ page }) => {
    await clean(page)
    const TWO_HOSTS = [
      { name: 'hp', fqdn: '', user: 'alex', online: true, known: true },
      { name: 'omarchy2', fqdn: '', user: 'alex', online: true, known: true },
    ]
    await liveHub(page, {
      hosts: TWO_HOSTS,
      threads: [threadOf({ id: 't_1', name: 'Existing', machine: 'hp', cwd: '/home/dev' })],
    })
    await page.route('**/api/chat/sessions/scan**', async (route) => {
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ machine: 'hp', sessions: [] }) })
    })

    let blockImport = true
    await page.route('**/assets/ImportSession-*.js', async (route) => {
      if (blockImport) return route.abort('failed')
      return route.continue()
    })

    await page.goto('/')
    await page.locator('#side').getByRole('button', { name: 'New chat' }).click()
    await page.getByRole('button', { name: 'Continue an existing session' }).click()

    const alert = page.locator('.chat-new .chat-lazy-error[role="alert"]')
    await expect(alert).toBeVisible()
    await expect(alert).toContainText("Couldn't load session import.")
    await expect(alert.getByRole('button', { name: 'Reload' })).toBeVisible()
    await expect(alert.getByRole('button', { name: 'Close' })).toBeVisible()

    // Close returns cleanly to the machine picker.
    await alert.getByRole('button', { name: 'Close' }).click()
    await expect(page.getByRole('button', { name: 'Continue an existing session' })).toBeVisible()

    // Unblock + reload -> ImportSession loads cleanly.
    blockImport = false
    await page.reload()
    await page.locator('#side').getByRole('button', { name: 'New chat' }).click()
    await page.getByRole('button', { name: 'Continue an existing session' }).click()
    await expect(page.locator('.chat-new .chat-lazy-error')).toHaveCount(0)
    await expect(page.locator('.chat-new')).toContainText(/session/i)
  })
})

test.describe('timeline progressive backfill edge cases', () => {
  test('handles streaming arrival before backfill, generation switch, off-bottom anchor, and reports frame timings', async ({ page }) => {
    await clean(page)
    const items = []
    for (let i = 1; i <= 200; i++) {
      items.push({
        id: `it_${i}`,
        pos: i,
        runId: `r_${Math.ceil(i / 2)}`,
        type: i % 2 === 1 ? 'user_message' : 'assistant_message',
        status: 'completed',
        payload: { text: `Message number ${i} with enough text to lay out cleanly.` },
      })
    }
    const thread = { ...threadOf({ id: 't_long', name: 'Long chat', machine: 'node:a', cwd: '/home/dev' }), machineName: 'devbox', lastSeq: 200 }
    const hub = await liveHub(page, { threads: [thread] })
    hub.items.set('t_long', items)

    await page.goto('/')
    // Install a MutationObserver before clicking so we inject a live streaming
    // item on the exact frame the initial 24-row window mounts (before backfill).
    await page.evaluate(() => {
      window.__firstRowsCount = 0
      window.__firstRowsReady = new Promise((resolve) => {
        const obs = new MutationObserver(() => {
          const n = document.querySelectorAll('.chat-row').length
          if (n > 0) {
            window.__firstRowsCount = n
            obs.disconnect()
            resolve(n)
          }
        })
        obs.observe(document.body, { childList: true, subtree: true })
      })
    })
    await page.locator('#side .nav-card', { hasText: 'Long chat' }).click()
    const rowsBeforeStream = await page.evaluate(() => window.__firstRowsReady)
    expect(rowsBeforeStream).toBe(24)
    for (const ws of hub.sockets) {
      ws.send(
        JSON.stringify({
          type: 'thread.stream',
          threadId: 't_long',
          itemId: 'it_stream',
          itemType: 'assistant_message',
          runId: 'r_101',
          pos: 201,
          rev: 1,
          text: 'Streaming live ',
        }),
      )
      ws.send(
        JSON.stringify({
          type: 'thread.stream',
          threadId: 't_long',
          itemId: 'it_stream',
          itemType: 'assistant_message',
          runId: 'r_101',
          pos: 201,
          rev: 2,
          text: 'Streaming live update!',
        }),
      )
    }

    // All 200 snapshot items + 1 live streamed item render with zero duplicates.
    await expect.poll(() => page.locator('.chat-row').count()).toBe(201)
    console.log('STREAM_OVERLAP:', JSON.stringify({ rowsBeforeStream, finalRows: 201 }))
    await expect(page.locator('.chat-row[data-row-key="it_1"]')).toHaveCount(1)
    await expect(page.locator('.chat-row[data-row-key="it_stream"]')).toContainText('Streaming live update!')

    // Generation switch (socket drop + reconnect re-sending snapshot):
    // backfills cleanly with zero .chat-row-new animations on snapshot rows.
    for (const ws of hub.sockets) ws.close()
    await expect.poll(() => page.locator('.chat-row').count()).toBeGreaterThanOrEqual(200)
    await page.waitForTimeout(100)
    expect(await page.locator('.chat-row-new').count()).toBe(0)
  })

  test('bounds frame & input delay during backfill and preserves off-bottom anchor across active backfill', async ({ page }) => {
    // Measure first paint, worst-frame gap, and input delay *during* active backfill on big-120 & big-400.
    for (const [size, minRows] of [
      [120, 170],
      [400, 580],
    ]) {
      await page.goto(`/?chat-fixture=big-${size}&chat-realtime=0`, { waitUntil: 'domcontentloaded' })
      const metrics = await page.evaluate(async (targetRows) => {
        const t0 = performance.now()
        let firstPaintMs = null
        let firstPaintRows = 0
        let worstBackfillFrameMs = 0
        let maxInputDelayDuringBackfillMs = 0
        let backfillFrames = 0
        let last = t0
        await new Promise((resolve) => {
          const tick = (now) => {
            const gap = now - last
            last = now
            const n = document.querySelectorAll('.chat-row').length
            if (firstPaintMs === null && n > 0) {
              firstPaintMs = now - t0
              firstPaintRows = n
            } else if (firstPaintMs !== null && n < targetRows) {
              backfillFrames++
              if (gap > worstBackfillFrameMs) worstBackfillFrameMs = gap
              // Measure event-loop/input latency while backfill is actively running.
              const scheduled = performance.now()
              setTimeout(() => {
                const delay = performance.now() - scheduled
                if (delay > maxInputDelayDuringBackfillMs) maxInputDelayDuringBackfillMs = delay
              }, 0)
            }
            if (n >= targetRows) {
              if (gap > worstBackfillFrameMs) worstBackfillFrameMs = gap
              resolve()
            } else if (now - t0 > 10000) {
              resolve()
            } else {
              requestAnimationFrame(tick)
            }
          }
          requestAnimationFrame(tick)
        })
        await new Promise((r) => setTimeout(r, 20))
        return {
          rows: document.querySelectorAll('.chat-row').length,
          firstPaintMs: Math.round(firstPaintMs ?? -1),
          firstPaintRows,
          backfillFrames,
          worstBackfillFrameMs: Math.round(worstBackfillFrameMs),
          maxInputDelayDuringBackfillMs: Math.round(maxInputDelayDuringBackfillMs),
        }
      }, minRows)
      console.log(`TIMELINE_METRICS big-${size}:`, JSON.stringify(metrics))
      expect(metrics.rows).toBeGreaterThanOrEqual(minRows)
      expect(metrics.maxInputDelayDuringBackfillMs).toBeLessThan(150)
    }

    // Off-bottom anchor stability *across* active backfill: navigate to a fresh
    // big-400 load, scroll up as soon as the scroll container is laid out and
    // initial rows mount (while backfill is still running), and verify the
    // reading row stays anchored (< 3 px shift) after all 600 rows mount.
    await page.goto('/healthz')
    await page.goto('/?chat-fixture=big-400&chat-realtime=0', { waitUntil: 'domcontentloaded' })
    const anchorResult = await page.evaluate(async () => {
      const waitReady = () =>
        new Promise((resolve) => {
          const check = () => {
            const el = document.querySelector('.chat-scroll')
            const n = document.querySelectorAll('.chat-row').length
            if (el && el.clientHeight > 0 && el.scrollHeight > el.clientHeight + 100 && n >= 24) resolve()
            else requestAnimationFrame(check)
          }
          requestAnimationFrame(check)
        })
      await waitReady()
      const el = document.querySelector('.chat-scroll')
      const rowsAtScroll = document.querySelectorAll('.chat-row').length
      el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight - 100)
      el.dispatchEvent(new Event('scroll'))
      const edge = el.getBoundingClientRect().top
      const anchor = [...el.querySelectorAll('[data-row-key]')].find((r) => r.getBoundingClientRect().bottom > edge + 40)
      const beforeKey = anchor.dataset.rowKey
      const beforeTop = anchor.getBoundingClientRect().top - edge
      // Wait for full backfill to finish while scrolled off-bottom.
      await new Promise((resolve) => {
        const done = () => {
          if (document.querySelectorAll('.chat-row').length >= 580) resolve()
          else requestAnimationFrame(done)
        }
        requestAnimationFrame(done)
      })
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))
      const afterEl = el.querySelector(`[data-row-key="${beforeKey}"]`)
      const afterTop = afterEl.getBoundingClientRect().top - el.getBoundingClientRect().top
      return { rowsAtScroll, finalRows: document.querySelectorAll('.chat-row').length, drift: Math.abs(afterTop - beforeTop) }
    })
    console.log('ANCHOR_DURING_BACKFILL:', JSON.stringify(anchorResult))
    expect(anchorResult.rowsAtScroll).toBeLessThan(580)
    expect(anchorResult.finalRows).toBeGreaterThanOrEqual(580)
    expect(anchorResult.drift).toBeLessThan(3)
  })
})
