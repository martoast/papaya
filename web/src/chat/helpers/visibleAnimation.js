// Looping animations run only while seen (docs/chat/14-interface-feel.md
// 14.2; T3's visibleAnimation.ts). A marked element gets the CSS custom
// property --visible-animation-state set to "running" while it intersects the
// viewport, the document is visible and the person has not asked for reduced
// motion, and "paused" otherwise. Its CSS uses
//   animation-play-state: var(--visible-animation-state, paused);
// will-change is set only while it runs. This is the one way a looping
// animation is added to the chat (14.12).

/** The custom property this helper writes. */
export const STATE_PROPERTY = '--visible-animation-state'

const REDUCED = '(prefers-reduced-motion: reduce)'

/**
 * Creates a tracker for looping animations. The environment is injectable for
 * tests; by default it is the page's.
 * @param {object} [env]
 * @param {typeof IntersectionObserver} [env.IntersectionObserverImpl]
 * @param {Document} [env.doc]
 * @param {(query: string) => MediaQueryList} [env.matchMedia]
 * @returns {{ mark: (el: HTMLElement) => () => void, unmark: (el: HTMLElement) => void, readonly size: number }}
 */
export function createVisibleAnimations({
  IntersectionObserverImpl = globalThis.IntersectionObserver,
  doc = globalThis.document,
  matchMedia = globalThis.matchMedia?.bind(globalThis),
} = {}) {
  const seen = new Map() // element -> intersecting
  const reduced = matchMedia?.(REDUCED) ?? null
  let observer = null

  const running = (el) => Boolean(seen.get(el)) && doc?.visibilityState === 'visible' && !reduced?.matches

  const paint = (el) => {
    const on = running(el)
    el.style.setProperty(STATE_PROPERTY, on ? 'running' : 'paused')
    el.style.willChange = on ? 'transform, opacity' : ''
  }

  const paintAll = () => {
    for (const el of seen.keys()) paint(el)
  }

  const attach = () => {
    doc?.addEventListener('visibilitychange', paintAll)
    reduced?.addEventListener?.('change', paintAll)
    if (IntersectionObserverImpl) {
      observer = new IntersectionObserverImpl((entries) => {
        for (const entry of entries) {
          if (!seen.has(entry.target)) continue
          seen.set(entry.target, entry.isIntersecting)
          paint(entry.target)
        }
      })
    }
  }

  const detach = () => {
    doc?.removeEventListener('visibilitychange', paintAll)
    reduced?.removeEventListener?.('change', paintAll)
    observer?.disconnect()
    observer = null
  }

  const api = {
    mark(el) {
      if (!seen.size) attach()
      // Without an observer there is no way to know, so assume it is seen.
      seen.set(el, !observer)
      paint(el)
      observer?.observe(el)
      return () => api.unmark(el)
    },

    unmark(el) {
      if (!seen.delete(el)) return
      observer?.unobserve(el)
      el.style.removeProperty(STATE_PROPERTY)
      el.style.willChange = ''
      if (!seen.size) detach()
    },

    get size() {
      return seen.size
    },
  }
  return api
}

let shared = null

/**
 * Marks an element of the page so its looping animation runs only while seen.
 * @param {HTMLElement} el
 * @returns {() => void} unmark
 */
export function markVisibleAnimation(el) {
  shared ??= createVisibleAnimations()
  return shared.mark(el)
}
