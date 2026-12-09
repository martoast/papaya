import { test } from 'node:test'
import assert from 'node:assert/strict'
import { browserZone, createPushApi, isIOS, keyBytes, pushSupport, readPush, sameKey, turnOff, turnOn, SUPPORT_WORDS } from './push.js'

const IPHONE = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1'
const MAC_CHROME = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36'
// 65 bytes, an uncompressed point's shape (0x04 first), as base64url.
const KEY = Buffer.from([4, ...Array.from({ length: 64 }, (_, i) => i)]).toString('base64url')

/** A browser: a worker registration whose push manager keeps one subscription. */
function fakeWin({ ua = MAC_CHROME, push = true, secure = true, standalone = false, permission = 'default', answer = 'granted', sub = null } = {}) {
  const log = []
  const state = { sub }
  const makeSub = (key) => ({
    endpoint: 'https://fcm.googleapis.com/fcm/send/new',
    options: { applicationServerKey: key.buffer },
    toJSON: () => ({ endpoint: 'https://fcm.googleapis.com/fcm/send/new', keys: { p256dh: 'P', auth: 'A' } }),
    unsubscribe: async () => {
      log.push('unsubscribe')
      state.sub = null
      return true
    },
  })
  const reg = {
    pushManager: {
      getSubscription: async () => state.sub,
      subscribe: async (opts) => {
        log.push(['subscribe', opts.userVisibleOnly, Buffer.from(opts.applicationServerKey).toString('base64url')])
        state.sub = makeSub(opts.applicationServerKey)
        return state.sub
      },
    },
  }
  const win = {
    isSecureContext: secure,
    navigator: { userAgent: ua, standalone, maxTouchPoints: 0, ...(push ? { serviceWorker: { ready: Promise.resolve(reg) } } : {}) },
    matchMedia: () => ({ matches: standalone }),
  }
  if (push) {
    win.PushManager = function () {}
    win.Notification = {
      permission,
      requestPermission: async () => {
        log.push('ask')
        win.Notification.permission = answer
        return answer
      },
    }
  }
  return { win, log, state }
}

function fakeFetch(answers) {
  const calls = []
  return {
    calls,
    fetch: async (url, init) => {
      calls.push({ url, method: init.method, body: init.body ? JSON.parse(init.body) : undefined })
      const [status, data] = answers.shift() ?? [204, null]
      return { status, ok: status >= 200 && status < 300, json: async () => data }
    },
  }
}

test('which browsers can take notifications, and the words for the rest', () => {
  assert.equal(pushSupport(fakeWin().win), 'ok')
  assert.equal(pushSupport(fakeWin({ secure: false }).win), 'insecure')
  // Safari on iPhone offers push only in the Home Screen app.
  assert.equal(pushSupport(fakeWin({ ua: IPHONE, push: false }).win), 'home-screen')
  assert.equal(pushSupport(fakeWin({ ua: IPHONE, push: false, standalone: true }).win), 'unsupported')
  assert.equal(pushSupport(fakeWin({ ua: IPHONE, standalone: true }).win), 'ok')
  assert.equal(pushSupport(fakeWin({ push: false }).win), 'unsupported')
  assert.equal(pushSupport(fakeWin({ permission: 'denied' }).win), 'denied')
  assert.match(SUPPORT_WORDS['home-screen'], /Add to Home Screen/)
  assert.ok(isIOS({ navigator: { userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari', maxTouchPoints: 5 } }), 'an iPad that says Mac')
  assert.ok(!isIOS({ navigator: { userAgent: MAC_CHROME, maxTouchPoints: 0 } }))
})

test('the key as bytes, and whether a subscription was made with it', () => {
  const b = keyBytes(KEY)
  assert.equal(b.length, 65)
  assert.equal(b[0], 4)
  assert.equal(b[64], 63)
  assert.ok(sameKey({ options: { applicationServerKey: b.buffer } }, KEY))
  assert.ok(!sameKey({ options: { applicationServerKey: new Uint8Array(65).buffer } }, KEY))
  assert.ok(sameKey({ options: {} }, KEY), 'a browser that does not say is taken at its word')
})

test('the hub routes', async () => {
  const f = fakeFetch([[200, { publicKey: KEY, subscribed: true }], [204, null], [204, null], [200, { sent: 2 }]])
  const api = createPushApi(f.fetch)
  assert.deepEqual(await api.status('https://fcm.googleapis.com/x?y'), { publicKey: KEY, subscribed: true })
  await api.save({ toJSON: () => ({ endpoint: 'https://e', keys: { p256dh: 'P', auth: 'A' }, expirationTime: null }) }, 'Chrome on Mac', 'Europe/Madrid')
  await api.remove('https://e')
  assert.deepEqual(await api.test(), { sent: 2 })
  assert.deepEqual(
    f.calls.map((c) => [c.method, c.url, c.body]),
    [
      ['GET', '/api/chat/push?endpoint=https%3A%2F%2Ffcm.googleapis.com%2Fx%3Fy', undefined],
      ['PUT', '/api/chat/push', { endpoint: 'https://e', keys: { p256dh: 'P', auth: 'A' }, label: 'Chrome on Mac', tz: 'Europe/Madrid' }],
      ['DELETE', '/api/chat/push', { endpoint: 'https://e' }],
      ['POST', '/api/chat/push/test', undefined],
    ],
  )
})

test('reading where this browser stands', async () => {
  // A hub without push: nothing to show.
  let f = fakeFetch([[404, { error: 'off', code: 'push_off' }]])
  assert.deepEqual(await readPush({ win: fakeWin().win, api: createPushApi(f.fetch) }), { state: 'none' })
  // No subscription in this browser: off, and the hub is asked without an endpoint.
  f = fakeFetch([[200, { publicKey: KEY, subscribed: false }]])
  assert.deepEqual(await readPush({ win: fakeWin().win, api: createPushApi(f.fetch) }), { state: 'off', publicKey: KEY })
  assert.equal(f.calls[0].url, '/api/chat/push')
  // Subscribed here and known to the hub: on.
  const { win } = fakeWin({ sub: { endpoint: 'https://fcm.googleapis.com/fcm/send/mine' } })
  f = fakeFetch([[200, { publicKey: KEY, subscribed: true }]])
  assert.deepEqual(await readPush({ win, api: createPushApi(f.fetch) }), { state: 'on', publicKey: KEY })
  assert.match(f.calls[0].url, /endpoint=https%3A%2F%2Ffcm/)
  // An iPhone in a Safari tab never asks the hub.
  f = fakeFetch([])
  assert.deepEqual(await readPush({ win: fakeWin({ ua: IPHONE, push: false }).win, api: createPushApi(f.fetch) }), { state: 'home-screen' })
  assert.equal(f.calls.length, 0)
})

test('turning on asks first, subscribes with the hub key and tells the hub', async () => {
  const { win, log } = fakeWin()
  const f = fakeFetch([[204, null]])
  assert.equal(await turnOn({ win, api: createPushApi(f.fetch), publicKey: KEY }), 'on')
  assert.deepEqual(log, ['ask', ['subscribe', true, KEY]])
  assert.equal(f.calls[0].method, 'PUT')
  assert.equal(f.calls[0].body.label, 'Chrome on Mac')
  assert.equal(f.calls[0].body.endpoint, 'https://fcm.googleapis.com/fcm/send/new')
  assert.equal(f.calls[0].body.tz, browserZone(), 'the browser says its time zone')
})

test('the browser zone, and a browser that cannot say', () => {
  assert.equal(browserZone({ DateTimeFormat: () => ({ resolvedOptions: () => ({ timeZone: 'America/Mexico_City' }) }) }), 'America/Mexico_City')
  assert.equal(browserZone({}), '')
  assert.equal(
    browserZone({
      DateTimeFormat: () => {
        throw new Error('no')
      },
    }),
    '',
  )
})

test('a browser already on tells the hub its zone again', async () => {
  const sub = { endpoint: 'https://fcm.googleapis.com/fcm/send/mine', toJSON: () => ({ endpoint: 'https://fcm.googleapis.com/fcm/send/mine', keys: { p256dh: 'P', auth: 'A' } }) }
  const f = fakeFetch([[200, { publicKey: KEY, subscribed: true }], [204, null]])
  assert.deepEqual(await readPush({ win: fakeWin({ sub }).win, api: createPushApi(f.fetch) }), { state: 'on', publicKey: KEY })
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(f.calls[1].method, 'PUT')
  assert.equal(f.calls[1].body.tz, browserZone())
})

test('turning on when the person says no subscribes nothing', async () => {
  const { win, log } = fakeWin({ answer: 'denied' })
  const f = fakeFetch([])
  assert.equal(await turnOn({ win, api: createPushApi(f.fetch), publicKey: KEY }), 'denied')
  assert.deepEqual(log, ['ask'])
  assert.equal(f.calls.length, 0)
})

test('a subscription made with another key is replaced', async () => {
  const old = { endpoint: 'https://fcm.googleapis.com/fcm/send/old', options: { applicationServerKey: new Uint8Array(65).buffer } }
  const { win, log, state } = fakeWin({ sub: old })
  old.unsubscribe = async () => {
    log.push('unsubscribe-old')
    state.sub = null
    return true
  }
  const f = fakeFetch([[204, null]])
  await turnOn({ win, api: createPushApi(f.fetch), publicKey: KEY })
  assert.deepEqual(log, ['ask', 'unsubscribe-old', ['subscribe', true, KEY]])
})

test('turning off: the hub forgets this browser, then the browser unsubscribes', async () => {
  const { win, log, state } = fakeWin()
  const f = fakeFetch([[204, null], [204, null]])
  await turnOn({ win, api: createPushApi(f.fetch), publicKey: KEY })
  assert.equal(await turnOff({ win, api: createPushApi(f.fetch) }), 'off')
  assert.deepEqual(f.calls[1], { url: '/api/chat/push', method: 'DELETE', body: { endpoint: 'https://fcm.googleapis.com/fcm/send/new' } })
  assert.equal(log.at(-1), 'unsubscribe')
  assert.equal(state.sub, null)
})
