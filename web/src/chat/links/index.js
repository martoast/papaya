// Settings > Linked Papayas, opened from the menu (an admin, on a hub with
// chat). Loaded only when opened.

import { h } from 'preact'
import { openModal } from '../devices/index.js'
import { LinksPanel } from './LinksPanel.jsx'
import { createLinksApi } from './api.js'
import '../devices/devices.css'
import './links.css'

/**
 * Opens the panel over the page. Resolves when it closes.
 * @param {HTMLElement} overlaysEl
 * @param {{api?: ReturnType<typeof createLinksApi>}} [o]
 */
export function openLinks(overlaysEl, { api = createLinksApi() } = {}) {
  return openModal(overlaysEl, 'links', (close) => h(LinksPanel, { api, onClose: close }))
}
