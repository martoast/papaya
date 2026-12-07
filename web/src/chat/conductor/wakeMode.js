// Wake mode: with it on, this device listens for "Hey Jarvis" and calls the
// Conductor when it hears it; a call that falls quiet hangs up sooner and
// the device listens again. Remembered per device. Pure wiring, tested in
// Node with a fake listener.

export const WAKE_KEY = 'papaya.wake'
export const WAKE_IDLE_MS = 45 * 1000 // a woken call hangs up after this much silence
const RESUME_AFTER_MS = 1500 // after a call, before listening again

/**
 * @param {{voice: {getState: () => any, subscribe: (fn: Function) => Function},
 *   call: (o: {idleMs: number}) => void, listener: any, storage?: Storage,
 *   onChange?: () => void, onError?: (msg: string) => void, chime?: () => void,
 *   setTimeoutFn?: typeof setTimeout}} o
 */
export function createWakeMode({ voice, call, listener, storage = globalThis.localStorage, onChange = () => {}, onError = () => {}, chime = () => {}, setTimeoutFn = setTimeout }) {
  let on = false
  let resumeTimer = null
  try {
    on = storage?.getItem(WAKE_KEY) === '1'
  } catch {
    on = false
  }

  const save = () => {
    try {
      storage?.setItem(WAKE_KEY, on ? '1' : '0')
    } catch {
      // not remembered
    }
  }

  const begin = () =>
    listener.start().catch((err) => {
      on = false
      save()
      onChange()
      onError(err?.name === 'NotAllowedError' ? 'Wake word needs the microphone: allow it for Papaya and turn it on again.' : 'The wake word could not start on this device.')
    })

  listener.onWake = () => {
    if (!on || voice.getState().active) return
    chime()
    call({ idleMs: WAKE_IDLE_MS })
  }

  voice.subscribe((s) => {
    if (!on) return
    clearTimeout(resumeTimer)
    if (s.active) listener.pause()
    else resumeTimer = setTimeoutFn(() => listener.resume(), RESUME_AFTER_MS)
  })

  if (on) begin()

  return {
    isOn: () => on,
    state: () => (on ? listener.state() : 'off'),
    toggle() {
      on = !on
      save()
      if (on) begin()
      else listener.stop()
      onChange()
    },
  }
}
