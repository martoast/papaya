// Listens on this device for the wake word and calls onWake when it is
// heard (wakeword.js). Everything runs in the page: the microphone's audio
// never leaves the device, and no voice call (no cost) exists until the
// phrase is heard. Loaded on demand: the runtime and the models are fetched
// only when wake mode is turned on.

import { createDetector, toInt16Scale } from './wakeword.js'
import { playEarcon } from './earcons.js'

export const WAKE_THRESHOLD = 0.85 // "Hey Travis" scored 0.66 in tests; "Hey Jarvis" 0.94-0.999
const COOLDOWN_MS = 3000
// After a wake or a resume the detector starts afresh and scores nothing
// until it has heard this many new frames (16 x 80 ms: its whole window).
export const WARMUP_FRAMES = 16

/**
 * @param {{onWake: (score: number) => void, onState?: (s: string) => void, threshold?: number,
 *   base?: string, mediaDevices?: any, AudioContextCtor?: any, AudioWorkletNodeCtor?: any,
 *   loadOrt?: () => Promise<any>, now?: () => number}} o
 */
export function createWakeListener({
  onWake,
  onState = () => {},
  threshold = WAKE_THRESHOLD,
  base = '/wakeword/',
  mediaDevices = globalThis.navigator?.mediaDevices,
  AudioContextCtor = globalThis.AudioContext,
  AudioWorkletNodeCtor = globalThis.AudioWorkletNode,
  loadOrt = () => import(/* @vite-ignore */ `${base}ort/ort.wasm.min.mjs`),
  makeDetector = createDetector,
  now = () => Date.now(),
}) {
  let state = 'off' // off | loading | listening | paused | error
  let stream = null
  let ctx = null
  let det = null
  let paused = false
  let busy = false
  let pending = null // the newest frame waiting while one is scored
  let last = 0
  let gen = 0
  let warmup = 0 // frames still to hear before scoring counts again
  // For the ?wake-debug readout: the mic's level and the best score lately.
  let rms = 0
  let peak = 0
  let peakAt = 0

  // Forget what was heard: the phrase that woke it is never scored twice.
  const fresh = () => {
    det?.reset?.()
    pending = null
    warmup = WARMUP_FRAMES
  }

  const set = (s) => {
    state = s
    onState(s)
  }

  async function score(frame) {
    busy = true
    try {
      let sum = 0
      for (let i = 0; i < frame.length; i++) sum += frame[i] * frame[i]
      rms = Math.sqrt(sum / frame.length)
      const s = await det.push(toInt16Scale(frame))
      if (s > peak || now() - peakAt > 3000) {
        peak = s
        peakAt = now()
      }
      if (warmup > 0) {
        warmup--
      } else if (!paused && s >= threshold && now() - last > COOLDOWN_MS) {
        last = now()
        fresh()
        api.onWake?.(s)
      }
    } catch {
      // a bad frame is skipped
    }
    busy = false
    if (pending) {
      const f = pending
      pending = null
      score(f)
    }
  }

  function onFrame(frame) {
    if (paused || !det) return
    if (busy) {
      pending = frame
      return
    }
    score(frame)
  }

  async function start() {
    if (state === 'listening' || state === 'loading' || state === 'paused') return
    const my = ++gen
    // Turned off while starting: every resource made so far is released and
    // the start goes no further (the mic is never left open).
    const cancelled = () => my !== gen
    set('loading')
    try {
      const ort = await loadOrt()
      if (cancelled()) return
      ort.env.wasm.wasmPaths = `${base}ort/`
      ort.env.wasm.numThreads = 1
      const d = await makeDetector({
        ort,
        mel: `${base}melspectrogram.onnx`,
        embedding: `${base}embedding_model.onnx`,
        wakeword: `${base}hey_jarvis_v0.1.onnx`,
      })
      if (cancelled()) return
      const st = await mediaDevices.getUserMedia({
        audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      })
      if (cancelled()) {
        for (const t of st.getTracks()) t.stop()
        return
      }
      stream = st // from here on, stop() releases the mic
      let c
      try {
        c = new AudioContextCtor({ sampleRate: 16000 })
      } catch {
        c = new AudioContextCtor()
      }
      ctx = c
      await c.audioWorklet.addModule(`${base}frames-worklet.js`)
      if (cancelled()) return
      const node = new AudioWorkletNodeCtor(c, 'papaya-frames')
      node.port.onmessage = (e) => onFrame(e.data)
      c.createMediaStreamSource(st).connect(node)
      det = d
      warmup = WARMUP_FRAMES
      if (c.state === 'suspended') {
        // Without a tap on this page yet, the browser holds audio back.
        const resume = () => c.resume().catch(() => {})
        globalThis.document?.addEventListener('pointerdown', resume, { once: true })
        resume()
      }
      set(paused ? 'paused' : 'listening')
    } catch (err) {
      if (cancelled()) return
      stop()
      set('error')
      throw err
    }
  }

  function stop() {
    gen++
    det = null
    pending = null
    for (const t of stream?.getTracks?.() ?? []) t.stop()
    stream = null
    ctx?.close?.().catch?.(() => {})
    ctx = null
    if (state !== 'error') set('off')
  }

  const api = {
    onWake,
    start,
    stop,
    // While a call runs: not listening for the phrase (the mic stays open).
    pause() {
      paused = true
      pending = null
      if (state === 'listening') set('paused')
    },
    resume() {
      paused = false
      fresh()
      if (state === 'paused') set('listening')
    },
    state: () => state,
    // What the mic hears (RMS, 0..1) and the best wake score in the last
    // few seconds: shown with ?wake-debug=1.
    level: () => ({ rms, peak: now() - peakAt > 3000 ? 0 : peak, threshold }),
  }
  return api
}

/** A short rising chime: the wake word was heard. */
export function chime(AudioContextCtor = globalThis.AudioContext) {
  playEarcon('woken', { AudioContextCtor })
}
