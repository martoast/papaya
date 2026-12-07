// The wake word's pipeline (wakeword.js) on real speech: 16 kHz recordings
// of "Hey Jarvis", "Hey Travis" and an ordinary sentence, through the same
// models the page loads (public/wakeword) and onnxruntime-web.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import * as ort from 'onnxruntime-web'
import { createDetector, FRAME } from './wakeword.js'
import { WAKE_THRESHOLD } from './wakeListener.js'

ort.env.wasm.numThreads = 1
const here = new URL('.', import.meta.url)
const model = (name) => new Uint8Array(readFileSync(new URL(`../../../public/wakeword/${name}`, here)))

async function maxScore(file) {
  const det = await createDetector({ ort, mel: model('melspectrogram.onnx'), embedding: model('embedding_model.onnx'), wakeword: model('hey_jarvis_v0.1.onnx') })
  const buf = readFileSync(new URL(`testdata/${file}`, here))
  const pcm = new Int16Array(buf.buffer, buf.byteOffset, buf.length / 2)
  const all = new Float32Array(32000 + pcm.length) // a second of silence each side
  all.set(pcm, 16000)
  let max = 0
  for (let i = 0; i + FRAME <= all.length; i += FRAME) max = Math.max(max, await det.push(all.subarray(i, i + FRAME)))
  return max
}

test('"Hey Jarvis" wakes; "Hey Travis" and a sentence do not', async () => {
  assert.ok((await maxScore('hey-jarvis.raw')) >= WAKE_THRESHOLD)
  assert.ok((await maxScore('hey-travis.raw')) < WAKE_THRESHOLD)
  assert.ok((await maxScore('weather.raw')) < 0.1)
})

test('reset forgets the phrase at once', async () => {
  const det = await createDetector({ ort, mel: model('melspectrogram.onnx'), embedding: model('embedding_model.onnx'), wakeword: model('hey_jarvis_v0.1.onnx') })
  const buf = readFileSync(new URL('testdata/hey-jarvis.raw', here))
  const pcm = new Int16Array(buf.buffer, buf.byteOffset, buf.length / 2)
  const all = new Float32Array(16000 + pcm.length)
  all.set(pcm, 16000)
  let max = 0
  for (let i = 0; i + FRAME <= all.length; i += FRAME) max = Math.max(max, await det.push(all.subarray(i, i + FRAME)))
  assert.ok(max >= WAKE_THRESHOLD)
  det.reset()
  const silence = new Float32Array(FRAME)
  for (let i = 0; i < 20; i++) assert.ok((await det.push(silence)) < 0.1, 'the phrase was scored again after reset')
})
