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
  return new Promise((resolve) => {
    const close = () => {
      document.removeEventListener('keydown', onKey, true)
      render(null, root)
      root.remove()
      if (opener && opener.isConnected && typeof opener.focus === 'function') opener.focus({ preventScroll: true })
      resolve()
    }
    const onKey = (e) => {
      if (e.key === 'Escape' && !e.repeat) {
        e.preventDefault()
        e.stopPropagation()
        close()
      }
    }
    document.addEventListener('keydown', onKey, true)
    root.addEventListener('pointerdown', (e) => {
      if (e.target === root) close()
    })
    render(h(DevicesPanel, { api, onClose: close, onSessionMinted: () => window.dispatchEvent(new CustomEvent(SESSION_EVENT)) }), root)
  })
}
