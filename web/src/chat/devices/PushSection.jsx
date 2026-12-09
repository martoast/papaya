// Settings > Machines > Phone notifications: this browser tells the person
// when an agent needs them, even with Papaya closed (Web Push; push.js).

import { useEffect, useState } from 'preact/hooks'
import { SUPPORT_WORDS, createPushApi, readPush, turnOff, turnOn } from './push.js'

/**
 * @param {{ api?: ReturnType<typeof createPushApi>, win?: object }} props
 */
export function PushSection({ api = createPushApi(), win = globalThis }) {
  // state: loading | on | off | none | a SUPPORT_WORDS key; busy while a tap works.
  const [s, setS] = useState({ state: 'loading', publicKey: '', busy: '', words: '', error: '' })
  const set = (patch) => setS((prev) => ({ ...prev, ...patch }))

  const load = async () => {
    try {
      const r = await readPush({ win, api })
      set({ state: r.state, publicKey: r.publicKey ?? '', error: '' })
    } catch (err) {
      set({ state: 'off', error: err?.message || 'Could not check notifications.' })
    }
  }
  useEffect(() => {
    load()
  }, [])

  const on = async () => {
    set({ busy: 'on', error: '', words: '' })
    try {
      const state = await turnOn({ win, api, publicKey: s.publicKey })
      set({ state, busy: '', words: state === 'on' ? 'On. Send a test to see one arrive.' : '' })
    } catch (err) {
      set({ busy: '', error: err?.message || 'Could not turn notifications on.' })
    }
  }
  const off = async () => {
    set({ busy: 'off', error: '', words: '' })
    try {
      set({ state: await turnOff({ win, api }), busy: '' })
    } catch (err) {
      set({ busy: '', error: err?.message || 'Could not turn notifications off.' })
    }
  }
  const test = async () => {
    set({ busy: 'test', error: '', words: '' })
    try {
      const r = await api.test()
      const n = r?.sent ?? 0
      set({ busy: '', words: n ? `Sent to ${n === 1 ? 'this device' : `${n} devices`}. It can take a few seconds.` : 'No device took it.' })
    } catch (err) {
      set({ busy: '', error: err?.message || 'Could not send a test.' })
    }
  }

  // A hub without push says nothing at all.
  if (s.state === 'none') return null

  return (
    <section class="dev-section push-section" aria-labelledby="push-title" data-push={s.state}>
      <h3 id="push-title" class="dev-section-title">
        Phone notifications
      </h3>
      {s.state === 'loading' ? <p class="dev-hint">Checking notifications…</p> : null}
      {SUPPORT_WORDS[s.state] ? <p class="dev-note">{SUPPORT_WORDS[s.state]}</p> : null}
      {s.state === 'off' ? (
        <>
          <p class="dev-note">Get a notification on this device when an agent needs you, even with Papaya closed.</p>
          <div class="dev-confirm">
            <button type="button" class="lg-pill-btn lg-pill-primary dev-btn" data-act="push-on" disabled={!!s.busy || !s.publicKey} onClick={on}>
              {s.busy === 'on' ? 'Turning on…' : 'Turn on'}
            </button>
          </div>
        </>
      ) : null}
      {s.state === 'on' ? (
        <>
          <p class="dev-note">
            <strong>On</strong> for this device.
          </p>
          <div class="dev-confirm">
            <button type="button" class="lg-pill-btn dev-btn" data-act="push-test" disabled={!!s.busy} onClick={test}>
              {s.busy === 'test' ? 'Sending…' : 'Send a test'}
            </button>
            <button type="button" class="lg-pill-btn dev-btn" data-act="push-off" disabled={!!s.busy} onClick={off}>
              {s.busy === 'off' ? 'Turning off…' : 'Turn off'}
            </button>
          </div>
        </>
      ) : null}
      {s.words ? (
        <p class="dev-ok" role="status">
          {s.words}
        </p>
      ) : null}
      {s.error ? (
        <p class="dev-error" role="alert">
          {s.error}
        </p>
      ) : null}
    </section>
  )
}
