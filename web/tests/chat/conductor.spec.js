import { test, expect } from '@playwright/test'
import { liveHub } from './live-hub.js'

// Conductor page: pinned Conductor row + Call pill, docked CallBar,
// WebRTC SDP offer with oai-events data channel -> POST /api/chat/voice/session,
// live captions from voice.caption, approval/notice banners, 403 needs_session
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

test('pinned Conductor row, Call pill -> WebRTC offer (oai-events) -> docked call bar, captions, approval banner, mute, hang up', async ({ page }) => {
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

  // Start call from the pinned Call pill.
  await pin.getByRole('button', { name: 'Call Conductor' }).click()
  const bar = page.locator('.cond-bar')
  await expect(bar).toBeVisible()
  await expect(bar).toContainText('Listening')

  // Verify oai-events data channel and SDP POST.
  const fv = await page.evaluate(() => window.__fakeVoice)
  expect(fv.channels).toContain('oai-events')
  expect(fv.getUserMediaCalls).toBe(1)
  expect(fv.remoteAnswer?.sdp).toBe('v=0\r\no=gpt-live-answer\r\n')
  expect(voiceCalls[0]).toEqual(['POST', { threadId: 't_cond', sdp: 'v=0\r\no=papaya-offer\r\n' }])

  // Pending approval banner appears under the call bar with 1-tap Open.
  const approvalBanner = page.locator('.cond-banner-approval')
  await expect(approvalBanner).toBeVisible()
  await expect(approvalBanner).toContainText('Approval waiting on hp')
  await expect(approvalBanner).toContainText('Neon')

  // Live captions from /ws/chat voice.caption render in the bar (not stored).
  for (const ws of hub.sockets) {
    ws.send(JSON.stringify({ type: 'voice.caption', threadId: 't_cond', callId: 'call_1', who: 'agent', text: 'Neon is waiting for your approval on hp.', final: true }))
  }
  await expect(bar.locator('.cond-caption')).toContainText('Conductor: Neon is waiting for your approval on hp.')

  // Mute toggles state.
  await bar.getByRole('button', { name: 'Mute microphone' }).click()
  await expect(bar).toContainText('Muted')

  // Hang up sends DELETE and closes the call bar.
  await bar.getByRole('button', { name: 'Hang up' }).click()
  await expect(bar).toHaveCount(0)
  expect(voiceCalls.some((c) => c[0] === 'DELETE' && c[1] === 'call_1')).toBe(true)
})

test('403 needs_session on voice/session shows ConfirmStep inline in the docked bar', async ({ page }) => {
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

  test('at 390 px: pinned Conductor Call pill and docked CallBar controls are >= 44 px and fit without overflow', async ({ page }) => {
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
    await expect(page.locator('.cond-bar')).toBeVisible()
    for (const sel of ['.cond-mute', '.cond-hangup', '.cond-banner-open']) {
      const box = await page.locator(sel).first().boundingBox()
      expect(box.height).toBeGreaterThanOrEqual(43.5)
    }
    expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
  })
})

test('voice drafts: confirm, discard, expired, failed, and revoked call end', async ({ page }) => {
  await installFakeWebRTC(page)
  const hub = await liveHub(page, { threads: [CONDUCTOR_THREAD] })
  const draftCalls = []
  await page.route('**/api/chat/voice/session', async (route) => {
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ callId: 'call_d1', sdp: 'v=0\r\no=ans\r\n' }) })
  })
  await page.route('**/api/chat/voice/call_d1/drafts/*', async (route) => {
    const req = route.request()
    const draftId = req.url().split('/').pop()
    const body = req.method() === 'POST' ? req.postDataJSON() : null
    draftCalls.push([req.method(), draftId, body])
    if (req.method() === 'POST') {
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ state: 'sent', runId: 'r_sent_1' }) })
    }
    return route.fulfill({ status: 204 })
  })
  await page.route('**/api/chat/voice/call_d1', async (route) => route.fulfill({ status: 204 }))

  const emit = (frame) => {
    for (const ws of hub.sockets) ws.send(JSON.stringify(frame))
  }

  await page.goto('/')
  await page.locator('.cond-pin .cond-call-pill').click()
  await expect(page.locator('.cond-bar')).toBeVisible()

  // 1. Confirm: voice.draft -> read-only card -> Send posts exact text -> removed.
  emit({
    type: 'voice.draft',
    threadId: 't_cond',
    callId: 'call_d1',
    draftId: 'vd_confirm',
    to: 'Conductor',
    text: 'Tell Henry2 to run the tests.',
    expiresAt: Date.now() + 120_000,
  })
  const confirmCard = page.locator('.cond-draft[data-draft-id="vd_confirm"]')
  await expect(confirmCard).toBeVisible()
  await expect(confirmCard).toContainText('Send to Conductor:')
  await expect(confirmCard.locator('.cond-draft-text')).toHaveText('Tell Henry2 to run the tests.')
  await expect(confirmCard.locator('input, textarea')).toHaveCount(0)
  await confirmCard.getByRole('button', { name: 'Send' }).click()
  await expect(confirmCard).toHaveCount(0)
  expect(draftCalls[0]).toEqual(['POST', 'vd_confirm', { text: 'Tell Henry2 to run the tests.' }])

  // 2. Discard: voice.draft -> Discard sends DELETE -> removed.
  emit({
    type: 'voice.draft',
    threadId: 't_cond',
    callId: 'call_d1',
    draftId: 'vd_discard',
    to: 'Conductor',
    text: 'Wrong instruction.',
    expiresAt: Date.now() + 120_000,
  })
  const discardCard = page.locator('.cond-draft[data-draft-id="vd_discard"]')
  await expect(discardCard).toBeVisible()
  await discardCard.getByRole('button', { name: 'Discard' }).click()
  await expect(discardCard).toHaveCount(0)
  expect(draftCalls[1]).toEqual(['DELETE', 'vd_discard', null])

  // 3. Expired: voice.draft.closed {state:'expired'} removes card and shows notice.
  emit({
    type: 'voice.draft',
    threadId: 't_cond',
    callId: 'call_d1',
    draftId: 'vd_exp',
    to: 'Conductor',
    text: 'Old spoken draft',
    expiresAt: Date.now() + 120_000,
  })
  await expect(page.locator('.cond-draft[data-draft-id="vd_exp"]')).toBeVisible()
  emit({ type: 'voice.draft.closed', threadId: 't_cond', callId: 'call_d1', draftId: 'vd_exp', state: 'expired' })
  await expect(page.locator('.cond-draft[data-draft-id="vd_exp"]')).toHaveCount(0)
  await expect(page.locator('.cond-draft-alert')).toContainText('expired')

  // 4. Failed: voice.draft.closed {state:'failed', error} removes card and shows hub error.
  emit({
    type: 'voice.draft',
    threadId: 't_cond',
    callId: 'call_d1',
    draftId: 'vd_fail',
    to: 'Conductor',
    text: 'Retry deploy',
    expiresAt: Date.now() + 120_000,
  })
  await expect(page.locator('.cond-draft[data-draft-id="vd_fail"]')).toBeVisible()
  emit({ type: 'voice.draft.closed', threadId: 't_cond', callId: 'call_d1', draftId: 'vd_fail', state: 'failed', error: 'Conductor is offline' })
  await expect(page.locator('.cond-draft[data-draft-id="vd_fail"]')).toHaveCount(0)
  await expect(page.locator('.cond-draft-alert')).toContainText('Conductor is offline')

  // 5. Revoked: voice.state {state:'ended', reason:'revoked'} ends call and says so plainly.
  emit({ type: 'voice.state', threadId: 't_cond', callId: 'call_d1', state: 'ended', reason: 'revoked' })
  await expect(page.locator('.cond-bar')).toHaveCount(0)
  await expect(page.locator('.cond-err-bar')).toContainText(/revoked|session expired/i)
})

test.describe('phone voice drafts', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('at 390 px: draft Send and Discard buttons are >= 44 px and fit without overflow', async ({ page }) => {
    await installFakeWebRTC(page)
    const hub = await liveHub(page, { threads: [CONDUCTOR_THREAD] })
    await page.route('**/api/chat/voice/session', async (route) => {
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ callId: 'call_p2', sdp: 'v=0\r\no=ans\r\n' }) })
    })
    await page.route('**/api/chat/voice/call_p2', async (route) => route.fulfill({ status: 204 }))

    await page.goto('/')
    await page.locator('.cond-pin .cond-call-pill').tap()
    await expect(page.locator('.cond-bar')).toBeVisible()
    for (const ws of hub.sockets) {
      ws.send(
        JSON.stringify({
          type: 'voice.draft',
          threadId: 't_cond',
          callId: 'call_p2',
          draftId: 'vd_phone',
          to: 'Conductor',
          text: 'Ask Sol to check the PR.',
          expiresAt: Date.now() + 120_000,
        }),
      )
    }
    const card = page.locator('.cond-draft[data-draft-id="vd_phone"]')
    await expect(card).toBeVisible()
    for (const sel of ['.cond-draft-send', '.cond-draft-discard']) {
      const box = await card.locator(sel).boundingBox()
      expect(box.height).toBeGreaterThanOrEqual(43.5)
    }
    expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
  })
})
