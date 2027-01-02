import { test, expect } from '@playwright/test'
import { liveHub } from './live-hub.js'

// Stubs getUserMedia + MediaRecorder so the real VoiceRecorder and WaveformMeter
// run end-to-end in headless Chromium without hardware audio devices.
const installFakeMic = (page) =>
  page.addInitScript(() => {
    const fakeStream = () => ({
      getTracks: () => [{ stop() {} }],
      getAudioTracks: () => [{ stop() {} }],
    })
    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: {
        getUserMedia: async () => fakeStream(),
      },
    })
    class FakeMediaRecorder {
      static isTypeSupported(t) {
        return t.startsWith('audio/webm')
      }
      constructor(stream, opts = {}) {
        this.stream = stream
        this.mimeType = opts.mimeType || 'audio/webm'
        this.state = 'inactive'
        this.ondataavailable = null
        this.onstop = null
      }
      start() {
        this.state = 'recording'
      }
      stop() {
        if (this.state === 'inactive') return
        this.state = 'inactive'
        const payload = new Uint8Array(2048).fill(7)
        this.ondataavailable?.({ data: new Blob([payload], { type: this.mimeType }) })
        this.onstop?.()
      }
    }
    window.MediaRecorder = FakeMediaRecorder
  })

async function setupVoicePage(page, { transcription = true, voiceSettable = true, transcribeHandler = null } = {}) {
  await installFakeMic(page)
  const hub = await liveHub(page, {})
  await page.route('**/api/capabilities', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ chat: true, transcription, voiceSettable }),
    }),
  )
  const posts = []
  await page.route('**/api/transcribe*', async (route) => {
    const url = new URL(route.request().url())
    posts.push({ thread: url.searchParams.get('thread'), session: url.searchParams.get('session') })
    if (transcribeHandler) return transcribeHandler(route, url)
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ text: 'check the deploy logs' }) })
  })
  await page.goto('/')
  await page.locator('aside.side').getByRole('button', { name: 'New chat' }).click()
  const view = page.locator('.chat-host[data-chat-tab-id="chat:t_new1"]')
  await expect(view).toBeVisible()
  return { hub, view, posts }
}

test('desktop composer voice: record and insert at caret without auto-sending, cancel with Esc, error leaves text alone', async ({ page }) => {
  let failNext = false
  const { hub, view, posts } = await setupVoicePage(page, {
    transcribeHandler: async (route) => {
      if (failNext) {
        failNext = false
        return route.fulfill({ status: 502, contentType: 'application/json', body: JSON.stringify({ error: 'transcription service unavailable' }) })
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ text: 'the deploy' }) })
    },
  })

  const input = view.locator('.chat-input')
  const mic = view.locator('.chat-comp-mic')

  // 1. Place caret in the middle of existing text, record, and insert at caret.
  await input.fill('check logs')
  await input.evaluate((el) => el.setSelectionRange(5, 5))
  await mic.click()
  await expect(mic).toHaveAttribute('data-voice-state', 'recording')
  await expect(view.locator('.chat-voice-wave')).toBeVisible()
  await page.waitForTimeout(420) // > VoiceRecorder's 350 ms mis-tap threshold
  await mic.click()
  await expect(mic).toHaveAttribute('data-voice-state', 'idle')

  await expect(input).toHaveValue('check the deploy logs')
  expect(posts).toEqual([{ thread: 't_new1', session: null }])
  // Never auto-sent:
  expect(hub.commands.filter((c) => c.type === 'message.send')).toEqual([])

  // 2. Esc cancels an active recording and sends nothing.
  await mic.click()
  await expect(mic).toHaveAttribute('data-voice-state', 'recording')
  await page.keyboard.press('Escape')
  await expect(mic).toHaveAttribute('data-voice-state', 'idle')
  expect(posts).toHaveLength(1)
  await expect(input).toHaveValue('check the deploy logs')

  // 3. Failed transcription shows the reason and leaves the composer text untouched.
  failNext = true
  await mic.click()
  await expect(mic).toHaveAttribute('data-voice-state', 'recording')
  await page.waitForTimeout(420)
  await mic.click()
  await expect(mic).toHaveAttribute('data-voice-state', 'idle')
  await expect(view.locator('.chat-banner-error')).toContainText('transcription service unavailable')
  await expect(input).toHaveValue('check the deploy logs')
})

test('desktop composer voice: not configured opens the voice setup dialog', async ({ page }) => {
  const { view } = await setupVoicePage(page, { transcription: false, voiceSettable: true })
  const mic = view.locator('.chat-comp-mic')
  await expect(mic).toHaveAttribute('data-setup', 'true')
  await mic.click()
  await expect(page.getByText(/OpenAI API key|Turn on voice/i).first()).toBeVisible()
})

test.describe('phone 390x844 touch voice', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('mic button is >= 44px on phone and inserts transcript on tap', async ({ page }) => {
    const { view, posts } = await setupVoicePage(page, { transcription: true })
    const mic = view.locator('.chat-comp-mic')
    await expect(mic).toBeVisible()
    const box = await mic.boundingBox()
    expect(box.width).toBeGreaterThanOrEqual(44)
    expect(box.height).toBeGreaterThanOrEqual(44)

    await mic.tap()
    await expect(mic).toHaveAttribute('data-voice-state', 'recording')
    await page.waitForTimeout(420)
    await mic.tap()
    await expect(mic).toHaveAttribute('data-voice-state', 'idle')
    await expect(view.locator('.chat-input')).toHaveValue('check the deploy logs')
    expect(posts).toEqual([{ thread: 't_new1', session: null }])
  })
})

test('dictation microphone stays pinned when the browser default changes and never falls back silently', async ({ page }) => {
  const { view } = await setupVoicePage(page)
  await page.evaluate(() => {
    const media = navigator.mediaDevices
    const get = media.getUserMedia
    window.requests = []
    media.enumerateDevices = async () => [
      { kind: 'audioinput', deviceId: 'default', label: 'Default - Phone' },
      { kind: 'audioinput', deviceId: 'cam', label: 'Webcam mic' },
      { kind: 'audioinput', deviceId: 'phone', label: 'Phone' },
      { kind: 'audiooutput', deviceId: 'speaker', label: 'Speaker' },
    ]
    media.getUserMedia = async ({ audio }) => {
      window.requests.push(audio.deviceId?.exact || 'default')
      if (window.unplugged) throw new DOMException('Unavailable', 'OverconstrainedError')
      return get()
    }
  })
  const mic = view.locator('.chat-comp-mic')
  await mic.click({ button: 'right' })
  const picker = page.getByRole('dialog', { name: 'Microphone' })
  await expect(picker.getByRole('radio')).toHaveCount(3)
  await picker.getByText('Webcam mic').click()
  await picker.getByText('Done').click()
  expect(await page.evaluate(() => window.requests)).toEqual([])
  await mic.click()
  await expect(mic).toHaveAttribute('data-voice-state', 'recording')
  await page.keyboard.press('Escape')
  await expect(mic).toHaveAttribute('data-voice-state', 'idle')
  await page.evaluate(() => { window.unplugged = true })
  await mic.click()
  await expect(view.getByText(/Selected mic unavailable/).first()).toBeVisible()
  expect(await page.evaluate(() => window.requests)).toEqual(['cam', 'cam'])
  await page.locator('#rail .rail-place[data-place="settings"]').click()
  await page.locator('.app-setting[data-menu="microphone"]').click()
  await expect(picker.getByRole('radio', { name: 'Webcam mic' })).toBeChecked()
  await picker.getByText('Default - Phone').click()
  expect(await page.evaluate(() => localStorage.getItem('papaya.dictationMic'))).toBeNull()
})
