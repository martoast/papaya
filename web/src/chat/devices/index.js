// Settings > Devices, opened from the menu (admin) or from an approval card
// whose hello says this device could be enrolled. Loaded only when opened.

import { h, render } from 'preact'
import { DevicesPanel } from './DevicesPanel.jsx'
import { MachinesPanel } from './MachinesPanel.jsx'
import { createDevicesApi } from './api.js'
import './devices.css'

/** Asks every chat connection on the page to reconnect (a new session needs a new hello). */
export const SESSION_EVENT = 'papaya:chat-session'

/**
 * Opens the unified Machines page (tailnet machines + approving devices + This device).
 */
export function openMachines(
  overlaysEl,
  { api = createDevicesApi(), setupApi = null, onClearCache = null, onConnectSetup = null, focusThisDevice = false } = {},
) {
  return openModal(overlaysEl, 'machines', (close) =>
    h(MachinesPanel, {
      devicesApi: api,
      setupApi,
      onClose: close,
      onClearCache,
      onConnectSetup,
      focusThisDevice,
    }),
  )
}

/**
 * Opens the unified Machines page scrolled to "This device" (called from
 * papaya:open-devices on approval cards).
 */
export function openDevices(overlaysEl, opts = {}) {
  return openMachines(overlaysEl, { ...opts, focusThisDevice: true })
}

export { DevicesPanel, MachinesPanel }

/**
 * A settings panel over the page, as a modal boundary: `view(close)` is what
 * it shows. Resolves when it closes. Settings > Accounts opens the same way.
 * @param {HTMLElement} overlaysEl
 * @param {string} name  data-modal of the scrim
 * @param {(close: () => void) => import('preact').ComponentChild} view
 */
export function openModal(overlaysEl, name, view) {
  const opener = document.activeElement
  const root = document.createElement('div')
  root.className = 'lg-scrim fixed inset-0 z-30 grid place-items-center'
  root.dataset.modal = name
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
        // The panel moves focus itself, so it can never leave: next or
        // previous of its own controls, wrapping at both ends.
        const list = focusables()
        e.preventDefault()
        if (!list.length) return
        const at = list.indexOf(document.activeElement)
        const next = e.shiftKey ? (at <= 0 ? list.length - 1 : at - 1) : at < 0 || at === list.length - 1 ? 0 : at + 1
        list[next].focus()
      }
    }
    document.addEventListener('keydown', onKey, true)
    root.addEventListener('pointerdown', (e) => {
      if (e.target === root) close()
    })
    render(view(close), root)
  })
}
