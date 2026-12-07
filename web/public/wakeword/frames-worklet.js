// Cuts the microphone into 80 ms frames of 16 kHz audio for the wake word
// (src/chat/conductor/wakeListener.js). A context that cannot run at 16 kHz
// is resampled here, linearly.
class PapayaFrames extends AudioWorkletProcessor {
  constructor() {
    super()
    this.frame = new Float32Array(1280)
    this.n = 0
    this.step = sampleRate / 16000
    this.pos = 0
    this.prev = 0
  }
  push(v) {
    this.frame[this.n++] = v
    if (this.n === 1280) {
      this.port.postMessage(this.frame.slice(0))
      this.n = 0
    }
  }
  process(inputs) {
    const ch = inputs[0] && inputs[0][0]
    if (!ch) return true
    if (this.step === 1) {
      for (let i = 0; i < ch.length; i++) this.push(ch[i])
      return true
    }
    // pos runs over [prev, ch[0], ch[1], ...]: index 0 is the last sample of
    // the block before.
    while (this.pos < ch.length) {
      const i = Math.floor(this.pos)
      const t = this.pos - i
      const a = i === 0 ? this.prev : ch[i - 1]
      const b = ch[i]
      this.push(a + (b - a) * t)
      this.pos += this.step
    }
    this.pos -= ch.length
    this.prev = ch[ch.length - 1]
    return true
  }
}
registerProcessor('papaya-frames', PapayaFrames)
