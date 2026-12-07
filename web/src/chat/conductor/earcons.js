// Short, distinct Web Audio earcons for the Conductor's ambient presence:
//   - woken:   warm rising fifth (E5 -> B5) — "I'm here, listening"
//   - working: soft low-mid double pulse (D4 -> F#4) — "on it"
//   - done:    clean resolved triad bloom (C5 -> E5 -> G5) — "finished"
//   - sleep:   gentle descending fourth (A4 -> E4) — "going back to sleep"
//
// Everything is synthesized in-browser with soft envelopes (no audio files to
// fetch, zero latency, works offline). Safe to call anywhere: missing or
// suspended Web Audio fails silently.

export const EARCONS = Object.freeze(['woken', 'working', 'done', 'sleep'])

const COOLDOWN_MS = Object.freeze({
  woken: 800,
  working: 2500,
  done: 1500,
  sleep: 1000,
})

function tone(ctx, { type = 'sine', freq, freqTo = null, start = 0, duration = 0.16, peak = 0.14, attack = 0.015 }) {
  const t0 = (ctx.currentTime ?? 0) + start
  const t1 = t0 + duration
  const osc = ctx.createOscillator()
  const gain = ctx.createGain()
  osc.type = type
  osc.frequency.setValueAtTime(freq, t0)
  if (freqTo != null && freqTo !== freq) {
    osc.frequency.exponentialRampToValueAtTime(Math.max(1, freqTo), t0 + duration * 0.65)
  }
  gain.gain.setValueAtTime(0.0001, t0)
  gain.gain.exponentialRampToValueAtTime(Math.max(0.0002, peak), t0 + Math.min(attack, duration * 0.4))
  gain.gain.exponentialRampToValueAtTime(0.0001, t1)
  osc.connect(gain).connect(ctx.destination)
  osc.start(t0)
  osc.stop(t1 + 0.01)
}

/**
 * Plays one short synthesized earcon.
 * Returns true if scheduled, false if unknown kind or audio unavailable.
 */
export function playEarcon(
  kind,
  { AudioContextCtor = globalThis.AudioContext || globalThis.webkitAudioContext, gainScale = 1, setTimeoutFn = setTimeout } = {},
) {
  if (!EARCONS.includes(kind) || typeof AudioContextCtor !== 'function') return false
  const s = Math.max(0.1, Math.min(1.5, Number(gainScale) || 1))
  try {
    const ctx = new AudioContextCtor()
    if (ctx.state === 'suspended' && typeof ctx.resume === 'function') {
      Promise.resolve(ctx.resume()).catch(() => {})
    }
    if (kind === 'woken') {
      // Rising luminous fifth: E5 -> B5 with a delicate octave shimmer.
      tone(ctx, { type: 'sine', freq: 659.25, freqTo: 987.77, start: 0, duration: 0.24, peak: 0.16 * s, attack: 0.018 })
      tone(ctx, { type: 'triangle', freq: 1318.5, start: 0.04, duration: 0.18, peak: 0.045 * s, attack: 0.015 })
    } else if (kind === 'working') {
      // Grounded, quiet double pulse: D4 -> F#4.
      tone(ctx, { type: 'sine', freq: 293.66, start: 0, duration: 0.09, peak: 0.09 * s, attack: 0.012 })
      tone(ctx, { type: 'sine', freq: 369.99, start: 0.095, duration: 0.12, peak: 0.085 * s, attack: 0.012 })
    } else if (kind === 'done') {
      // Crisp, warm major triad resolution: C5 -> E5 -> G5.
      tone(ctx, { type: 'sine', freq: 523.25, start: 0, duration: 0.14, peak: 0.11 * s, attack: 0.012 })
      tone(ctx, { type: 'sine', freq: 659.25, start: 0.065, duration: 0.16, peak: 0.11 * s, attack: 0.012 })
      tone(ctx, { type: 'sine', freq: 783.99, start: 0.13, duration: 0.22, peak: 0.12 * s, attack: 0.015 })
    } else if (kind === 'sleep') {
      // Soft descending fourth: A4 -> E4.
      tone(ctx, { type: 'sine', freq: 440, start: 0, duration: 0.15, peak: 0.11 * s, attack: 0.015 })
      tone(ctx, { type: 'sine', freq: 329.63, start: 0.11, duration: 0.22, peak: 0.095 * s, attack: 0.018 })
    }
    setTimeoutFn(() => {
      try {
        ctx.close?.()?.catch?.(() => {})
      } catch {
        // ignore
      }
    }, 700)
    return true
  } catch {
    return false
  }
}

/**
 * Cooldown-guarded earcon player that also maps voice state & notice
 * transitions onto earcons without chattering.
 */
export function createEarconPlayer({
  play = (kind) => playEarcon(kind),
  now = () => Date.now(),
  cooldowns = COOLDOWN_MS,
} = {}) {
  const last = new Map()
  let muted = false

  function trigger(kind) {
    if (muted || !EARCONS.includes(kind)) return false
    const t = now()
    const gap = cooldowns[kind] ?? 1000
    const prev = last.get(kind) ?? -Infinity
    if (t - prev < gap) return false
    last.set(kind, t)
    return play(kind) !== false
  }

  /**
   * Decides whether a voiceClient state change warrants an earcon:
   * - entering 'thinking' -> 'working'
   * - a new 'done' notice or 'done' activity during a session -> 'done'
   * - an active session ending -> 'sleep'
   */
  function onVoiceChange(prev, next) {
    if (!next || next === prev) return null
    if (prev?.active && !next.active && next.state === 'ended') {
      return trigger('sleep') ? 'sleep' : null
    }
    if (next.active && prev?.state !== 'thinking' && next.state === 'thinking') {
      return trigger('working') ? 'working' : null
    }
    if (next.active && next.activity && next.activity !== prev?.activity) {
      if (next.activity.kind === 'working') return trigger('working') ? 'working' : null
      if (next.activity.kind === 'done') return trigger('done') ? 'done' : null
    }
    const prevTop = prev?.notices?.[0]?.id
    const nextTop = next.notices?.[0]
    if (nextTop && nextTop.id !== prevTop && nextTop.kind === 'done' && !nextTop.working) {
      return trigger('done') ? 'done' : null
    }
    return null
  }

  return {
    play: trigger,
    onVoiceChange,
    setMuted: (v) => {
      muted = Boolean(v)
    },
    isMuted: () => muted,
  }
}
