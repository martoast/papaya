// The timeline's scrolling (docs/chat/04-chat-ui.md 4.2, 14.7, 12 Part 5):
//
// - Following: within 48 px of the end of the timeline's own scroll
//   container. While following, new content keeps the end in view.
// - Released: the person scrolled away. The row they are reading stays put
//   through new content, earlier turns loading, folds and resizes (the browser's
//   own scroll anchoring is off, so it never corrects twice).
// - A new turn, while following, puts its message 24 px from the top. A spacer
//   below the content makes that possible when the answer is still short; it
//   shrinks as the answer grows, and when it reaches zero the end is followed
//   again. Clamped when the content is too short to scroll that far.
// - The jump button appears 150 ms after leaving the end and hides at once.
//
// Only the DOM-free decisions are exported for unit tests; the controller is
// covered by the browser spec.

import { systemClock } from './helpers/clock.js'

export const FOLLOW_SLACK_PX = 48
export const TURN_TOP_PX = 24
export const JUMP_DELAY_MS = 150

/** Whether a scroll position counts as "at the end". */
export function atEnd({ scrollTop, scrollHeight, clientHeight }) {
  return scrollHeight - clientHeight - scrollTop <= FOLLOW_SLACK_PX
}

/**
 * The spacer height that lets a pinned turn sit 24 px from the top.
 * @param {number} viewport      the container's client height
 * @param {number} belowPinTop   content height from the pinned row's top to the content's end (spacer excluded)
 */
export function spacerFor(viewport, belowPinTop) {
  return Math.max(0, Math.round(viewport - TURN_TOP_PX - belowPinTop))
}

/**
 * Whether a new turn should be pinned 24 px from the top.
 * Short conversations stay bottom-anchored until they overflow the viewport so
 * the first messages sit above the composer and the crossover never jumps.
 */
export function shouldPinTurn(overflowed, following) {
  return Boolean(overflowed && following)
}

/**
 * @param {object} o
 * @param {HTMLElement} o.el        the scroll container
 * @param {HTMLElement} o.content   the element whose size changes with the rows
 * @param {HTMLElement} o.spacer    an element after the content, height set here
 * @param {(visible: boolean) => void} o.onJump
 * @param {string} [o.rowSelector]
 */
export function createScroller({ el, content, spacer, onJump, rowSelector = '[data-row-key]', clock = systemClock, ResizeObserverImpl = globalThis.ResizeObserver }) {
  let following = true
  let pinned = null // the row element of a new turn
  let anchor = null // { key, offset } while released
  let overflowed = false // whether content has already overflowed the viewport
  let jumpTimer = null
  let jumpShown = false
  let lastWrite = null // the scrollTop our last write set, until its event arrives

  const top = (row) => row.getBoundingClientRect().top - el.getBoundingClientRect().top + el.scrollTop
  const maxTop = () => Math.max(0, el.scrollHeight - el.clientHeight)
  const overflows = () => el.clientHeight > 0 && content.offsetHeight > el.clientHeight

  const setTop = (value) => {
    const v = Math.max(0, Math.min(value, maxTop()))
    if (Math.abs(el.scrollTop - v) < 1) return
    el.scrollTop = v
    lastWrite = el.scrollTop
  }

  const showJump = (show) => {
    if (show) {
      if (jumpShown || jumpTimer !== null) return
      jumpTimer = clock.setTimeout(() => {
        jumpTimer = null
        jumpShown = true
        onJump(true)
      }, JUMP_DELAY_MS)
      return
    }
    if (jumpTimer !== null) {
      clock.clearTimeout(jumpTimer)
      jumpTimer = null
    }
    if (jumpShown) {
      jumpShown = false
      onJump(false)
    }
  }

  const setSpacer = (px) => {
    const v = `${px}px`
    if (spacer.style.height !== v) spacer.style.height = v
  }

  // The first row whose bottom is below the top edge: what the person reads.
  const captureAnchor = () => {
    const rows = content.querySelectorAll(rowSelector)
    const edge = el.getBoundingClientRect().top
    let lo = 0
    let hi = rows.length - 1
    let found = null
    while (lo <= hi) {
      const mid = (lo + hi) >> 1
      if (rows[mid].getBoundingClientRect().bottom > edge) {
        found = rows[mid]
        hi = mid - 1
      } else lo = mid + 1
    }
    anchor = found ? { key: found.getAttribute('data-row-key'), offset: found.getBoundingClientRect().top - edge } : null
  }

  const settle = () => {
    if (!overflows()) {
      overflowed = false
      pinned = null
      anchor = null
      following = true
      el.dataset.following = 'true'
      showJump(false)
      setSpacer(0)
      setTop(0)
      return
    }
    overflowed = true
    if (pinned && pinned.isConnected) {
      const pinTop = top(pinned)
      const below = top(spacer) - pinTop
      const px = spacerFor(el.clientHeight, below)
      setSpacer(px)
      if (px === 0) pinned = null // the answer filled the view: follow the end
      else {
        setTop(pinTop - TURN_TOP_PX)
        return
      }
    } else {
      pinned = null
      setSpacer(0)
    }
    if (following) {
      setTop(maxTop())
      return
    }
    if (anchor) {
      const row = content.querySelector(`[data-row-key="${CSS.escape(anchor.key)}"]`)
      if (row) setTop(top(row) - anchor.offset)
    }
  }

  // The event of our own write is recognised by its value, never by a flag: it
  // must not re-capture the anchor, because rows above may already have laid
  // out at their real size and moved the reading line (the next resize
  // correction would then keep the wrong line). A flag skipping "the next
  // event" could instead swallow the person's own scroll when a write fired
  // no event. Both were seen in review; any other position is the person's.
  const onScroll = () => {
    if (lastWrite !== null && Math.abs(el.scrollTop - lastWrite) < 1) {
      lastWrite = null
      return
    }
    lastWrite = null
    const end = atEnd(el)
    if (!end) {
      pinned = null
      setSpacer(0)
    }
    following = end
    el.dataset.following = String(end)
    showJump(!end)
    if (!end) captureAnchor()
  }

  el.style.overflowAnchor = 'none'
  el.addEventListener('scroll', onScroll, { passive: true })
  const ro = ResizeObserverImpl ? new ResizeObserverImpl(() => settle()) : null
  ro?.observe(content)
  ro?.observe(el)
  settle()

  return {
    get following() {
      return following
    },

    /** Puts a new turn's row 24 px from the top, only while following and already overflowing. */
    placeTurn(row) {
      if (!row) return
      if (!shouldPinTurn(overflowed, following)) {
        settle()
        return
      }
      pinned = row
      settle()
    },

    /** Back to the end; the jump button hides at once. */
    scrollToEnd() {
      following = true
      el.dataset.following = 'true'
      pinned = null
      anchor = null
      showJump(false)
      settle()
    },

    /** Call before inserting content above (earlier turns): keeps the reading line. */
    holdPosition() {
      if (!following) captureAnchor()
    },

    /** Re-applies the rules after the rows changed (also done on resize). */
    settle,

    dispose() {
      el.removeEventListener('scroll', onScroll)
      ro?.disconnect()
      showJump(false)
    },
  }
}
