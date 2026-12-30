// A socket's thread views share a single ephemeral list. Nothing is
// persisted or carried across a change of identity or a disconnect.
export function createNoticeList({ doc = globalThis.document, clock = globalThis, request = fetch } = {}) {
  const listeners = new Set()
  let connected = false
  let current = []
  let timer = null
  let pending = null

  function publish(list) {
    current = list
    for (const fn of listeners) fn(list)
  }

  async function poll() {
    timer = null
    if (!connected || !listeners.size || doc.visibilityState !== 'visible' || pending) return
    const controller = new AbortController()
    pending = controller
    try {
      const response = await request('/api/chat/humancheck', {
        signal: controller.signal, credentials: 'same-origin', headers: { Accept: 'application/json' },
      })
      if (pending !== controller) return
      if (!response.ok) {
        if (response.status === 401 || response.status === 403) publish([])
        return
      }
      const list = await response.json()
      if (pending === controller) publish(Array.isArray(list) ? list : [])
    } catch {
      // Transient failure. The next tick retries while the page is visible.
    } finally {
      if (pending === controller) {
        pending = null
        timer = clock.setTimeout(poll, 4000)
      }
    }
  }

  function reset() {
    clock.clearTimeout(timer)
    timer = null
    pending?.abort()
    pending = null
    publish([])
    poll()
  }

  return {
    identity(ready) {
      connected = ready
      reset()
    },
    subscribe(fn) {
      listeners.add(fn)
      fn(current)
      if (listeners.size === 1) {
        doc.addEventListener('visibilitychange', reset)
        poll()
      }
      return () => {
        if (!listeners.delete(fn) || listeners.size) return
        doc.removeEventListener('visibilitychange', reset)
        reset()
      }
    },
  }
}
