import { test, expect } from '@playwright/test'
import { liveHub } from './live-hub.js'

// Conductor ambient voice presence:
// - pinned Conductor presence card (Talk + Hey Jarvis toggle)
// - WebRTC SDP offer with oai-events data channel -> POST /api/chat/voice/session
// - ambient presence overlay (orb/waveform states, live captions, activity line, quiet Done exit)
// - minimised ambient strip with live snippet + approval/notice banners
// - clean sleep ending (no red alert on idle/done), 403 needs_session ConfirmStep, revoked ending
// - voice origin pill & voice_call divider in the timeline, and phone 390px ergonomics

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

test('ambient presence: orb states, live captions, activity line, mute, minimise strip, quiet Done', async ({ page }) => {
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
  // No card on top of the list: the call and "Hey Jarvis" are in the footer.
  await expect(page.locator('.cond-pin')).toHaveCount(0)
  const voice = page.locator('.nav-foot .nav-voice')
  await expect(voice).toBeVisible()
  await expect(voice.locator('.nav-wake')).toBeVisible()

  // Start compact Jarvis ambient presence from the footer's Talk button (never covers the workspace).
  await voice.getByRole('button', { name: 'Talk to Conductor' }).click()
  const hud = page.locator('.jarvis-hud')
  await expect(hud).toBeVisible()
  await expect(page.locator('.call-screen')).toHaveCount(0)
  await expect(hud.locator('.jarvis-name')).toHaveText('Conductor')
  await expect(hud.locator('.presence-orb')).toHaveAttribute('data-state', 'listening')
  await expect(hud.locator('.jarvis-state')).toHaveText('Listening')
  // Compact background HUD: stays slim at the top so the workspace remains visible underneath.
  expect((await hud.boundingBox()).height).toBeLessThan(100)
  await expect(page.locator('.nav-card', { hasText: 'Neon' }).first()).toBeVisible()

  // Verify oai-events data channel and SDP POST.
  const fv = await page.evaluate(() => window.__fakeVoice)
  expect(fv.channels).toContain('oai-events')
  expect(fv.getUserMediaCalls).toBe(1)
  expect(fv.remoteAnswer?.sdp).toBe('v=0\r\no=gpt-live-answer\r\n')
  expect(voiceCalls[0]).toEqual(['POST', { threadId: 't_cond', sdp: 'v=0\r\no=papaya-offer\r\n' }])

  // Pending approval surfaces right in the dock banner with 1-tap Open.
  const approvalBanner = page.locator('.cond-banner-approval')
  await expect(approvalBanner).toContainText('Approval waiting on hp')
  await expect(approvalBanner).toContainText('Neon')

  // Thinking state + explicit activity line ("Sent to the builder…") + live captions.
  for (const ws of hub.sockets) {
    ws.send(JSON.stringify({ type: 'voice.caption', threadId: 't_cond', callId: 'call_1', who: 'you', text: 'Tell the builder to run the tests.', final: true }))
    ws.send(JSON.stringify({ type: 'voice.state', threadId: 't_cond', callId: 'call_1', state: 'thinking' }))
    ws.send(JSON.stringify({ type: 'voice.activity', threadId: 't_cond', callId: 'call_1', kind: 'working', text: 'Sent to the builder…' }))
  }
  await expect(hud.locator('.presence-orb')).toHaveAttribute('data-state', 'thinking')
  await expect(hud.locator('.jarvis-state')).toHaveText('Thinking…')
  await expect(hud.locator('.jarvis-ticker')).toContainText('Sent to the builder…')

  // Expanding the compact HUD tray reveals the live captions log and activity line without blocking the page.
  await hud.locator('.jarvis-main').click()
  await expect(hud.locator('.jarvis-tray')).toBeVisible()
  await expect(hud.locator('.presence-activity')).toContainText('Sent to the builder…')
  await expect(hud.locator('.jarvis-captions')).toContainText('Tell the builder to run the tests.')

  // Speaking state + agent caption.
  for (const ws of hub.sockets) {
    ws.send(JSON.stringify({ type: 'voice.state', threadId: 't_cond', callId: 'call_1', state: 'speaking' }))
    ws.send(JSON.stringify({ type: 'voice.caption', threadId: 't_cond', callId: 'call_1', who: 'agent', text: 'Sent to the builder. Neon is also waiting for your approval on hp.', final: true }))
  }
  await expect(hud.locator('.presence-orb')).toHaveAttribute('data-state', 'speaking')
  await expect(hud.locator('.jarvis-state')).toHaveText('Speaking')
  await expect(hud.locator('.jarvis-captions')).toContainText('Neon is also waiting for your approval on hp.')

  // Mute toggles orb to muted.
  await hud.getByRole('button', { name: 'Mute' }).click()
  await expect(hud.getByRole('button', { name: 'Unmute' })).toHaveAttribute('aria-pressed', 'true')
  await expect(hud.locator('.presence-orb')).toHaveAttribute('data-state', 'muted')

  // Escape quietly collapses the captions tray while keeping Jarvis active in the top bar.
  await page.keyboard.press('Escape')
  await expect(hud.locator('.jarvis-tray')).toHaveCount(0)
  await expect(hud).toBeVisible()

  // Quiet Done closes the presence and sends DELETE.
  await hud.getByRole('button', { name: 'End call' }).click()
  await expect(page.locator('.jarvis-hud')).toHaveCount(0)
  await expect(page.locator('.cond-err-bar')).toHaveCount(0)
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
  await page.locator('.nav-voice').getByRole('button', { name: 'Talk to Conductor' }).click()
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
  await page.locator('.nav-card', { hasText: 'Conductor' }).first().click()
  await expect(page.locator('.chat-voice-pill')).toContainText('Voice')
  await expect(page.locator('.chat-voice-call')).toContainText('Voice call · 3m 12s')
  await expect(page.locator('.chat-handoff[data-rotation="true"]')).toContainText('Fresh context')
  await expect(page.locator('.chat-handoff[data-rotation="true"]')).not.toContainText('→')
  // Header also shows Talk button for Conductor thread.
  await expect(page.locator('.chat-head-call-btn')).toBeVisible()
})

test.describe('phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('at 390 px: the Conductor call is a round button in the dock, Hey Jarvis a switch in Settings; controls are >= 44 px and fit without overflow', async ({ page }) => {
    await installFakeWebRTC(page)
    await liveHub(page, { threads: [CONDUCTOR_THREAD, WORKER_THREAD] })
    await page.route('**/api/chat/voice/session', async (route) => {
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ callId: 'call_p1', sdp: 'v=0\r\no=ans\r\n' }) })
    })
    await page.route('**/api/chat/voice/call_p1', async (route) => route.fulfill({ status: 204 }))

    await page.goto('/')
    // No card on top of the list: the Conductor's chat is an ordinary row.
    await expect(page.locator('.cond-pin')).toHaveCount(0)
    const callPill = page.locator('.ph-dock .ph-voice')
    await expect(callPill).toBeVisible()
    expect((await callPill.boundingBox()).height).toBeGreaterThanOrEqual(43.5)
    await page.locator('.ph-tab[aria-label="Settings"]').tap()
    const wake = page.locator('.ph-wake-setting')
    await expect(wake).toBeVisible()
    await expect(wake).toHaveAttribute('aria-checked', 'false')
    expect((await wake.boundingBox()).height).toBeGreaterThanOrEqual(43.5)
    await expect(callPill).toBeVisible() // the call stays reachable from every tab
    await page.locator('.ph-tab[aria-label="Chats"]').tap()

    await callPill.tap()
    const hud = page.locator('.jarvis-hud')
    await expect(hud).toBeVisible()
    // Compact HUD leaves the chat list visible underneath instead of taking over the screen.
    expect((await hud.boundingBox()).height).toBeLessThan(120)
    for (const name of ['End call', 'Mute']) {
      const box = await hud.getByRole('button', { name }).boundingBox()
      expect(box.height).toBeGreaterThanOrEqual(43.5)
      expect(box.y + box.height).toBeLessThanOrEqual(844)
    }
    expect(await page.evaluate(() => document.scrollingElement.scrollWidth <= document.scrollingElement.clientWidth)).toBe(true)
  })
})

test('a revoked session ends with plain explanation; a clean idle end returns quietly to sleep', async ({ page }) => {
  await installFakeWebRTC(page)
  const hub = await liveHub(page, { threads: [CONDUCTOR_THREAD] })
  let n = 0
  await page.route('**/api/chat/voice/session', async (route) => {
    n++
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ callId: `call_d${n}`, sdp: 'v=0\r\no=ans\r\n' }) })
  })
  await page.route('**/api/chat/voice/call_d*', async (route) => route.fulfill({ status: 204 }))
  await page.goto('/')

  // Clean idle end: returns to sleep quietly with no error alert.
  await page.locator('.nav-voice .nav-call').click()
  await expect(page.locator('.jarvis-hud')).toBeVisible()
  for (const ws of hub.sockets) ws.send(JSON.stringify({ type: 'voice.state', threadId: 't_cond', callId: 'call_d1', state: 'ended', reason: 'idle' }))
  await expect(page.locator('.jarvis-hud')).toHaveCount(0)
  await expect(page.locator('.cond-err-bar')).toHaveCount(0)

  // Revoked end: ends and explains plainly.
  await page.locator('.nav-voice .nav-call').click()
  await expect(page.locator('.jarvis-hud')).toBeVisible()
  for (const ws of hub.sockets) ws.send(JSON.stringify({ type: 'voice.state', threadId: 't_cond', callId: 'call_d2', state: 'ended', reason: 'revoked' }))
  await expect(page.locator('.jarvis-hud')).toHaveCount(0)
  await expect(page.locator('.cond-err-bar')).toContainText(/revoked|session expired/i)
})

test('wake-mode toggle shows visible listening feedback in sidebar and page standby strip, and turns off cleanly', async ({ page }) => {
  await liveHub(page, { threads: [CONDUCTOR_THREAD, WORKER_THREAD] })
  await page.goto('/')
  const wakeBtn = page.locator('.nav-voice .nav-wake')
  await expect(wakeBtn).toBeVisible()
  await expect(wakeBtn).toHaveAttribute('aria-pressed', 'false')
  await expect(page.locator('.wake-strip')).toHaveCount(0)

  // Turn on "Hey Jarvis": loads local wakeword models and enters listening state.
  await wakeBtn.click()
  await expect(wakeBtn).toHaveAttribute('aria-pressed', 'true')
  const strip = page.locator('.wake-strip')
  await expect(strip).toBeVisible()
  await expect(strip).toHaveAttribute('data-state', 'listening', { timeout: 30_000 })
  await expect(strip).toContainText('Listening for “Hey Jarvis”')
  await expect(wakeBtn).toHaveAttribute('data-state', 'listening')

  // Turning off via the standby strip clears both the strip and sidebar state.
  await strip.getByRole('button', { name: 'Stop listening for Hey Jarvis' }).click()
  await expect(page.locator('.wake-strip')).toHaveCount(0)
  await expect(wakeBtn).toHaveAttribute('aria-pressed', 'false')
})

test('conductor.focus opens target chat cleanly with compact Jarvis HUD; followUp shows visible text next to Go ahead; ?voice=1 shows compact quick launch', async ({ page }) => {
  await installFakeWebRTC(page)
  const hub = await liveHub(page, { threads: [CONDUCTOR_THREAD, WORKER_THREAD] })
  await page.route('**/api/chat/voice/session', async (route) => {
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ callId: 'call_f1', sdp: 'v=0\r\no=ans\r\n' }) })
  })
  await page.route('**/api/chat/voice/call_f1', async (route) => route.fulfill({ status: 204 }))

  // ?voice=1 opens the compact 1-tap quick-launch bar (workspace visible underneath) and strips the query param.
  await page.goto('/?voice=1')
  const quick = page.locator('.voice-quick-launch')
  await expect(quick).toBeVisible()
  expect((await quick.boundingBox()).height).toBeLessThan(100)
  expect(new URL(page.url()).searchParams.get('voice')).toBeNull()

  // Tapping "Tap to talk" starts the compact Jarvis ambient HUD.
  await quick.locator('.voice-quick-tap').click()
  const hud = page.locator('.jarvis-hud')
  await expect(hud).toBeVisible()
  await expect(page.locator('.voice-quick-launch')).toHaveCount(0)

  // Expand the tray, then send conductor.focus: opens Neon's chat and collapses the tray.
  await hud.locator('.jarvis-main').click()
  await expect(hud.locator('.jarvis-tray')).toBeVisible()
  for (const ws of hub.sockets) {
    ws.send(JSON.stringify({ type: 'conductor.focus', kind: 'chat', threadId: 't_neon', name: 'Neon' }))
  }
  await expect(hud.locator('.jarvis-tray')).toHaveCount(0)
  await expect(hud).toBeVisible()
  await expect(page.locator('.chat-header >> visible=true')).toContainText('Neon')

  // conductor.notice with followUp displays the exact follow-up text visibly right next to "Go ahead"
  // and clicking "Go ahead" sends a real person message to Conductor.
  for (const ws of hub.sockets) {
    ws.send(JSON.stringify({
      type: 'conductor.notice',
      threadId: 't_cond',
      targetThreadId: 't_neon',
      about: 'Neon',
      kind: 'done',
      text: 'UI ready',
      followUp: 'tell Henry to deploy',
    }))
  }
  const noticeBanner = page.locator('.cond-banner', { hasText: 'UI ready' })
  await expect(noticeBanner).toContainText('Next: tell Henry to deploy')
  const goBtn = noticeBanner.locator('.cond-banner-go')
  await expect(goBtn).toBeVisible()
  await goBtn.click()
  await expect(goBtn).toHaveCount(0)
  await expect(noticeBanner).toHaveCount(0)
  const sent = hub.commands.filter((f) => f.type === 'message.send' && f.threadId === 't_cond')
  expect(sent.length).toBeGreaterThanOrEqual(1)
  expect(sent[sent.length - 1].text).toContain('Neon finished — go ahead: tell Henry to deploy')
})
