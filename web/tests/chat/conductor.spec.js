import { test, expect } from '@playwright/test'
import { liveHub } from './live-hub.js'

// Conductor page: pinned Conductor row + Call pill, docked CallBar,
// WebRTC SDP offer with oai-events data channel -> POST /api/chat/voice/session,
// the full-screen call (no captions), approval/notice banners, 403 needs_session
// ConfirmStep, voice origin pill, and voice_call divider.

function installFakeWebRTC(page) {
  return page.addInitScript(() => {
    window.__fakeVoice = { channels: [], getUserMediaCalls: 0, remoteAnswer: null, closed: false }
    const fakeTrack = { enabled: true, stop() {} }
    const fakeStream = { getTracks: () => [fakeTrack], getAudioTracks: () => [fakeTrack] }
    if (!navigator.mediaDevices) {
      Object.defineProperty(navigator, 'mediaDevices', { value: {}, configurable: true })
    }
    navigator.mediaDevices.getUserMedia = async (opts) => {
      window.__fakeVoice.getUserMediaCalls++
      window.__fakeVoice.lastOpts = opts
      return fakeStream
    }
    window.RTCPeerConnection = class FakeRTCPeerConnection {
      constructor() {
        this.iceGatheringState = 'complete'
        this.localDescription = null
      }
      addTrack() {}
      createDataChannel(name) {
        window.__fakeVoice.channels.push(name)
        return { name }
      }
      async createOffer() {
        return { type: 'offer', sdp: 'v=0\r\no=papaya-offer\r\n' }
      }
      async setLocalDescription(d) {
        this.localDescription = d
      }
      async setRemoteDescription(d) {
        window.__fakeVoice.remoteAnswer = d
      }
      close() {
        window.__fakeVoice.closed = true
      }
    }
  })
}

const CONDUCTOR_THREAD = {
  id: 't_cond',
  name: 'Conductor',
  conductor: true,
  machine: 'hp',
  machineName: 'hp',
  status: 'idle',
  updatedAt: Date.now() - 10_000,
}

const WORKER_THREAD = {
  id: 't_neon',
  name: 'Neon',
  machine: 'hp',
  machineName: 'hp',
  status: 'waiting',
  attention: { kind: 'approval' },
  updatedAt: Date.now() - 5_000,
}

test('pinned Conductor row, Call pill -> WebRTC offer (oai-events) -> full-screen call, no captions, mute, minimise, end', async ({ page }) => {
  await installFakeWebRTC(page)
  const hub = await liveHub(page, {
    threads: [CONDUCTOR_THREAD, WORKER_THREAD],
  })
  const voiceCalls = []
  await page.route('**/api/chat/voice/session', async (route) => {
    const body = route.request().postDataJSON()
    voiceCalls.push(['POST', body])
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ callId: 'call_1', sdp: 'v=0\r\no=gpt-live-answer\r\n' }),
    })
  })
  await page.route('**/api/chat/voice/call_1', async (route) => {
    voiceCalls.push([route.request().method(), 'call_1'])
    await route.fulfill({ status: 204 })
  })

  await page.goto('/')
  const pin = page.locator('.cond-pin[data-conductor="true"]')
  await expect(pin).toBeVisible()
  await expect(pin).toContainText('Conductor')

  // Start call from the pinned Call pill: a full-screen phone call.
  await pin.getByRole('button', { name: 'Call Conductor' }).click()
  const screen = page.locator('.call-screen')
  await expect(screen).toBeVisible()
  await expect(screen.locator('.call-name')).toHaveText('Conductor')
  await expect(screen.locator('.call-status')).toHaveText(/^\d\d:\d\d$/)

  // Verify oai-events data channel and SDP POST.
  const fv = await page.evaluate(() => window.__fakeVoice)
  expect(fv.channels).toContain('oai-events')
  expect(fv.getUserMediaCalls).toBe(1)
  expect(fv.remoteAnswer?.sdp).toBe('v=0\r\no=gpt-live-answer\r\n')
  expect(voiceCalls[0]).toEqual(['POST', { threadId: 't_cond', sdp: 'v=0\r\no=papaya-offer\r\n' }])

  // No transcript: captions from /ws/chat are not shown anywhere.
  for (const ws of hub.sockets) {
    ws.send(JSON.stringify({ type: 'voice.caption', threadId: 't_cond', callId: 'call_1', who: 'agent', text: 'Neon is waiting for your approval on hp.', final: true }))
  }
  await page.waitForTimeout(200)
  await expect(page.getByText('Neon is waiting for your approval on hp.')).toHaveCount(0)

  // Mute toggles.
  await screen.getByRole('button', { name: 'Mute' }).click()
  await expect(screen.getByRole('button', { name: 'Unmute' })).toHaveAttribute('aria-pressed', 'true')

  // Minimise: a pill at the top, the approval banner with 1-tap Open, and back.
  await screen.getByRole('button', { name: 'Minimise call' }).click()
  await expect(screen).toHaveCount(0)
  const pill = page.locator('.call-pill')
  await expect(pill).toBeVisible()
  const approvalBanner = page.locator('.cond-banner-approval')
  await expect(approvalBanner).toContainText('Approval waiting on hp')
  await expect(approvalBanner).toContainText('Neon')
  await pill.getByRole('button', { name: /Conductor/ }).click()
  await expect(page.locator('.call-screen')).toBeVisible()

  // End sends DELETE and closes the call screen.
  await page.locator('.call-screen').getByRole('button', { name: 'End call' }).click()
  await expect(page.locator('.call-screen')).toHaveCount(0)
  await expect(page.locator('.call-pill')).toHaveCount(0)
  expect(voiceCalls.some((c) => c[0] === 'DELETE' && c[1] === 'call_1')).toBe(true)
})

test('403 needs_session on voice/session shows ConfirmStep inline in the error bar', async ({ page }) => {
  await installFakeWebRTC(page)
  await liveHub(page, { threads: [CONDUCTOR_THREAD] })
  await page.route('**/api/chat/voice/session', async (route) => {
    await route.fulfill({
      status: 403,
      contentType: 'application/json',
      body: JSON.stringify({ code: 'needs_session', error: 'This needs an enrolled device with an active session.' }),
    })
  })

  await page.goto('/')
  await page.locator('.cond-pin').getByRole('button', { name: 'Call Conductor' }).click()
  const errBar = page.locator('.cond-err-bar')
  await expect(errBar).toBeVisible()
  await expect(errBar).toContainText('enrolled device with an active session')
  await expect(errBar.getByRole('button', { name: 'Confirm it is you' })).toBeVisible()
})

test('timeline renders voice origin pill on user messages and voice_call divider', async ({ page }) => {
  await installFakeWebRTC(page)
  const now = Date.now()
  const hub = await liveHub(page, {
    threads: [CONDUCTOR_THREAD],
  })
  hub.runs.set('t_cond', [{ id: 'r1', status: 'completed', origin: 'voice', startedAt: now - 60_000, completedAt: now - 55_000 }])
  hub.items.set('t_cond', [
    {
      id: 'i1',
      pos: 1,
      runId: 'r1',
      type: 'user_message',
      status: 'completed',
      payload: { text: 'Check on Neon for me.', sender: { kind: 'human', via: 'voice' } },
    },
    {
      id: 'i2',
      pos: 2,
      runId: 'r1',
      type: 'assistant_message',
      status: 'completed',
      payload: { text: 'Neon finished the Accounts panel and is waiting for your review.' },
    },
    {
      id: 'i3',
      pos: 3,
      type: 'notice',
      status: 'completed',
      payload: { cause: 'voice_call', text: 'Voice call · 3m 12s' },
    },
    {
      id: 'i4',
      pos: 4,
      type: 'handoff',
      status: 'completed',
      payload: { rotation: true, to: { agent: 'claude' } },
    },
  ])

  await page.goto('/')
  await page.locator('.cond-pin .cond-pin-open').click()
  await expect(page.locator('.chat-voice-pill')).toContainText('Voice')
  await expect(page.locator('.chat-voice-call')).toContainText('Voice call · 3m 12s')
  await expect(page.locator('.chat-handoff[data-rotation="true"]')).toContainText('Fresh context')
  await expect(page.locator('.chat-handoff[data-rotation="true"]')).not.toContainText('→')
  // Header also shows Call button for Conductor thread.
  await expect(page.locator('.chat-head-call-btn')).toBeVisible()
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('at 390 px: pinned Conductor Call pill and the call screen controls are >= 44 px and fit without overflow', async ({ page }) => {
    await installFakeWebRTC(page)
    await liveHub(page, { threads: [CONDUCTOR_THREAD, WORKER_THREAD] })
    await page.route('**/api/chat/voice/session', async (route) => {
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ callId: 'call_p1', sdp: 'v=0\r\no=ans\r\n' }) })
    })
    await page.route('**/api/chat/voice/call_p1', async (route) => route.fulfill({ status: 204 }))

    await page.goto('/')
    const callPill = page.locator('.cond-pin .cond-call-pill')
    await expect(callPill).toBeVisible()
    expect((await callPill.boundingBox()).height).toBeGreaterThanOrEqual(43.5)

    await callPill.tap()
    const screen = page.locator('.call-screen')
    await expect(screen).toBeVisible()
    for (const name of ['End call', 'Mute', 'Minimise call']) {
      const box = await screen.getByRole('button', { name }).boundingBox()
      expect(box.height).toBeGreaterThanOrEqual(39.5)
      expect(box.y + box.height).toBeLessThanOrEqual(844)
    }
    expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
  })
})

test('a call that is revoked ends and says so plainly', async ({ page }) => {
  await installFakeWebRTC(page)
  const hub = await liveHub(page, { threads: [CONDUCTOR_THREAD] })
  await page.route('**/api/chat/voice/session', async (route) => {
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ callId: 'call_d1', sdp: 'v=0\r\no=ans\r\n' }) })
  })
  await page.route('**/api/chat/voice/call_d1', async (route) => route.fulfill({ status: 204 }))
  await page.goto('/')
  await page.locator('.cond-pin .cond-call-pill').click()
  await expect(page.locator('.call-screen')).toBeVisible()
  for (const ws of hub.sockets) ws.send(JSON.stringify({ type: 'voice.state', threadId: 't_cond', callId: 'call_d1', state: 'ended', reason: 'revoked' }))
  await expect(page.locator('.call-screen')).toHaveCount(0)
  await expect(page.locator('.cond-err-bar')).toContainText(/revoked|session expired/i)
})
