// Wake mode in a real browser: Chrome's fake microphone plays a recording
// of "Hey Jarvis"; the on-device detector hears it and the call starts.
import { test, expect } from '@playwright/test'
import { fileURLToPath } from 'node:url'

const wav = fileURLToPath(new URL('./hey-jarvis.wav', import.meta.url))

test.use({
  launchOptions: { args: ['--use-fake-ui-for-media-stream', '--use-fake-device-for-media-stream', `--use-file-for-fake-audio-capture=${wav}`] },
  permissions: ['microphone'],
})

// The listener as wake mode runs it: the runtime and models from
// /wakeword/, the frame worklet, 16 kHz capture, the detector.
test('"Hey Jarvis" from the microphone wakes the listener', async ({ page }) => {
  await page.goto('/?chat-fixture=08-composer&chat-realtime=0')
  const score = await page.evaluate(() => window.papayaWakeTest(), undefined, { timeout: 60000 })
  expect(score).toBeGreaterThanOrEqual(0.85)
})
