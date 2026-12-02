// Tooltips (14.6, 12 Part 5): open 600 ms after the pointer rests on, or
// keyboard focus reaches, an element with data-tip; open at once when another
// tooltip closed less than 400 ms ago. The shortcut, when the element names
// one with data-tip-key, is read from the binding table.
//
// The timing is a small pure machine (createTipTimer) so it is tested in
// Node; installTooltips wires it to the page with one shared element.

import { systemClock } from './clock.js'
import { shortcutLabel } from '../shortcuts.js'

export const OPEN_DELAY_MS = 600
export const WARM_WINDOW_MS = 400

/**
 * @param {{clock?: object, show: (target: any) => void, hide: () => void}} o
 */
export function createTipTimer({ clock = systemClock, show, hide }) {
  let timer = null
  let current = null
  let closedAt = -Infinity

  const cancel = () => {
    if (timer !== null) clock.clearTimeout(timer)
    timer = null
  }

  return {
    enter(target) {
      if (current === target) return
      cancel()
      if (current) {
        // Moving straight from one tip to the next: no wait.
        hide()
        current = target
        show(target)
        return
      }
      if (clock.now() - closedAt < WARM_WINDOW_MS) {
        current = target
        show(target)
        return
      }
      timer = clock.setTimeout(() => {
        timer = null
        current = target
        show(target)
      }, OPEN_DELAY_MS)
    },
    leave() {
      cancel()
      if (!current) return
      current = null
      closedAt = clock.now()
      hide()
    },
    get current() {
      return current
    },
  }
}

/**
 * Installs tooltips for elements with data-tip inside root.
 * @param {HTMLElement} root
 * @returns {() => void} uninstall
 */
export function installTooltips(root, { doc = globalThis.document, clock = systemClock } = {}) {
  const tip = doc.createElement('div')
  tip.className = 'chat-tip'
  tip.setAttribute('role', 'tooltip')
  tip.id = `chat-tip-${Math.random().toString(36).slice(2)}`
  tip.hidden = true
  doc.body.appendChild(tip)

  const show = (el) => {
    const key = el.dataset.tipKey ? shortcutLabel(el.dataset.tipKey) : ''
    tip.textContent = key ? `${el.dataset.tip} · ${key}` : el.dataset.tip
    tip.hidden = false
    const r = el.getBoundingClientRect()
    const w = tip.offsetWidth
    tip.style.left = `${Math.max(8, Math.min(r.left + r.width / 2 - w / 2, doc.documentElement.clientWidth - w - 8))}px`
    tip.style.top = `${Math.max(8, r.top - tip.offsetHeight - 6)}px`
    el.setAttribute('aria-describedby', tip.id)
  }
  const hide = () => {
    tip.hidden = true
    for (const el of root.querySelectorAll(`[aria-describedby="${tip.id}"]`)) el.removeAttribute('aria-describedby')
  }
  const timer = createTipTimer({ clock, show, hide })
  const targetOf = (e) => e.target?.closest?.('[data-tip]')

  const over = (e) => {
    const t = targetOf(e)
    if (t && root.contains(t)) timer.enter(t)
    else timer.leave()
  }
  const focusIn = (e) => {
    const t = targetOf(e)
    if (t && t.matches(':focus-visible')) timer.enter(t)
  }
  const leave = () => timer.leave()
  const key = (e) => {
    if (e.key === 'Escape' && timer.current) timer.leave()
  }

  root.addEventListener('pointerover', over)
  root.addEventListener('pointerleave', leave)
  root.addEventListener('focusin', focusIn)
  root.addEventListener('focusout', leave)
  root.addEventListener('pointerdown', leave)
  root.addEventListener('keydown', key)
  return () => {
    root.removeEventListener('pointerover', over)
    root.removeEventListener('pointerleave', leave)
    root.removeEventListener('focusin', focusIn)
    root.removeEventListener('focusout', leave)
    root.removeEventListener('pointerdown', leave)
    root.removeEventListener('keydown', key)
    tip.remove()
  }
}
