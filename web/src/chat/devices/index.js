// Settings > Devices, opened from the menu (admin) or from an approval card
// whose hello says this device could be enrolled. Loaded only when opened.

import { h, render } from 'preact'
import { DevicesPanel } from './DevicesPanel.jsx'
import { createDevicesApi } from './api.js'
import './devices.css'

/** Asks every chat connection on the page to reconnect (a new session needs a new hello). */
export const SESSION_EVENT = 'papaya:chat-session'

/**
 * Opens the panel over the page. Resolves when it closes; focus returns to
 * what had it before (14.6).
 * @param {HTMLElement} overlaysEl
 * @param {{api?: ReturnType<typeof createDevicesApi>}} [o]
 */
export function openDevices(overlaysEl, { api = createDevicesApi() } = {}) {
  const opener = document.activeElement
  const root = document.createElement('div')
  root.className = 'lg-scrim fixed inset-0 z-30 grid place-items-center'
  root.dataset.modal = 'devices'
  overlaysEl.appendChild(root)
  // A modal boundary: everything outside the panel is inert (no focus, no
  // pointer, no keys reach the chat's approval controls underneath) until it
  // closes, and Tab and Shift+Tab wrap inside it.
  const inerted = []
  for (let n = root; n && n.parentElement && n !== document.body; n = n.parentElement) {
    for (const sib of n.parentElement.children) {
      if (sib !== n && !sib.inert) {
        sib.inert = true
        inerted.push(sib)
      }
    }
  }
  const focusables = () =>
    [...root.querySelectorAll('button, input, select, textarea, a[href], [tabindex]:not([tabindex="-1"])')].filter(
      (el) => !el.disabled && el.getClientRects().length,
    )
  return new Promise((resolve) => {
    const close = () => {
      document.removeEventListener('keydown', onKey, true)
      render(null, root)
      root.remove()
      for (const el of inerted) el.inert = false
      // Back to what opened it; if that is gone or hidden, to the composer.
      const back =
        opener && opener.isConnected && opener.getClientRects?.().length && typeof opener.focus === 'function'
          ? opener
          : document.querySelector('.chat-host[data-active="true"] [data-composer]') ?? document.querySelector('[data-composer]')
      back?.focus({ preventScroll: true })
      resolve()
    }
    const onKey = (e) => {
      if (e.key === 'Escape' && !e.repeat) {
        e.preventDefault()
        e.stopPropagation()
        close()
        return
      }
      if (e.key === 'Tab') {
        const list = focusables()
        if (!list.length) return
        const first = list[0]
        const last = list[list.length - 1]
        const inside = root.contains(document.activeElement)
        if (e.shiftKey && (document.activeElement === first || !inside)) {
          e.preventDefault()
          last.focus()
        } else if (!e.shiftKey && (document.activeElement === last || !inside)) {
          e.preventDefault()
          first.focus()
        }
      }
    }
    document.addEventListener('keydown', onKey, true)
    root.addEventListener('pointerdown', (e) => {
      if (e.target === root) close()
    })
    render(h(DevicesPanel, { api, onClose: close }), root)
  })
}
