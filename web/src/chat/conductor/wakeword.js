// On-device wake word ("Hey Jarvis"): openWakeWord's models
// (github.com/dscripka/openWakeWord, models CC BY-NC-SA 4.0) run in the
// browser through onnxruntime-web. No audio leaves the device; the voice
// call (and its cost) starts only when the phrase is heard.
//
// The streaming pipeline is openWakeWord's (openwakeword/utils.py
// AudioFeatures): 16 kHz int16 audio in frames of 1280 samples (80 ms); each
// frame and the 480 samples before it go through the melspectrogram model
// (x / 10 + 2); the last 76 mel frames give one 96-value embedding per
// frame; the wake-word model scores the last 16 embeddings.

export const FRAME = 1280 // samples per step (80 ms at 16 kHz)
const CONTEXT = 480 // extra samples the melspectrogram model needs
const MEL_FRAMES = 76 // mel frames per embedding
const MEL_BINS = 32
const EMBEDDINGS = 16 // embeddings per score
const EMB_SIZE = 96

/**
 * Loads the three models and returns a detector: push(frame) takes 1280
 * int16 samples and resolves with the wake-word score (0..1) for the audio
 * so far.
 * @param {{ort: any, mel: any, embedding: any, wakeword: any}} o  models as
 *   URLs or bytes; ort is onnxruntime-web (or -node).
 */
export async function createDetector({ ort, mel, embedding, wakeword }) {
  const opts = { executionProviders: ['wasm'] }
  const [melS, embS, wwS] = await Promise.all([
    ort.InferenceSession.create(mel, opts),
    ort.InferenceSession.create(embedding, opts),
    ort.InferenceSession.create(wakeword, opts),
  ])
  let raw, melBuf, embBuf
  // Forget all audio heard so far: openWakeWord's start (the mel buffer of
  // ones, no embeddings). After a wake or a pause, the phrase that woke it
  // must not be scored again.
  function reset() {
    raw = new Float32Array(0) // the last samples (FRAME + CONTEXT kept)
    melBuf = []
    for (let i = 0; i < MEL_FRAMES; i++) melBuf.push(new Float32Array(MEL_BINS).fill(1))
    embBuf = []
    for (let i = 0; i < EMBEDDINGS; i++) embBuf.push(new Float32Array(EMB_SIZE))
  }
  reset()

  const run = async (s, data, dims) => {
    const out = await s.run({ [s.inputNames[0]]: new ort.Tensor('float32', data, dims) })
    return out[s.outputNames[0]].data
  }

  async function push(frame) {
    // Keep FRAME + CONTEXT samples: the new frame and what came before it.
    const next = new Float32Array(Math.min(raw.length + frame.length, FRAME + CONTEXT))
    const all = new Float32Array(raw.length + frame.length)
    all.set(raw)
    for (let i = 0; i < frame.length; i++) all[raw.length + i] = frame[i]
    next.set(all.subarray(all.length - next.length))
    raw = next
    if (raw.length < FRAME + CONTEXT) return 0

    const melOut = await run(melS, raw, [1, raw.length])
    const frames = melOut.length / MEL_BINS
    for (let f = 0; f < frames; f++) {
      const row = new Float32Array(MEL_BINS)
      for (let b = 0; b < MEL_BINS; b++) row[b] = melOut[f * MEL_BINS + b] / 10 + 2
      melBuf.push(row)
    }
    while (melBuf.length > MEL_FRAMES) melBuf.shift()

    const embIn = new Float32Array(MEL_FRAMES * MEL_BINS)
    melBuf.forEach((row, i) => embIn.set(row, i * MEL_BINS))
    const emb = await run(embS, embIn, [1, MEL_FRAMES, MEL_BINS, 1])
    embBuf.push(Float32Array.from(emb))
    while (embBuf.length > EMBEDDINGS) embBuf.shift()

    const wwIn = new Float32Array(EMBEDDINGS * EMB_SIZE)
    embBuf.forEach((e, i) => wwIn.set(e, i * EMB_SIZE))
    const score = await run(wwS, wwIn, [1, EMBEDDINGS, EMB_SIZE])
    return score[0]
  }
  return { push, reset }
}

/** Float audio (-1..1) to the int16 scale the models expect. */
export function toInt16Scale(f32) {
  const out = new Float32Array(f32.length)
  for (let i = 0; i < f32.length; i++) out[i] = Math.max(-1, Math.min(1, f32[i])) * 32767
  return out
}
