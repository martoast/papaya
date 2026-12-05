// Settings > Accounts, opened from the menu (the owner, on a hub that holds
// provider accounts). Loaded only when opened.

import { h } from 'preact'
import { openModal } from '../devices/index.js'
import { createDevicesApi } from '../devices/api.js'
import { AccountsPanel } from './AccountsPanel.jsx'
import { createAccountsApi } from './api.js'
import '../devices/devices.css'
import './accounts.css'

/**
 * Opens the panel over the page. Resolves when it closes.
 * @param {HTMLElement} overlaysEl
 * @param {{api?: ReturnType<typeof createAccountsApi>, devicesApi?: ReturnType<typeof createDevicesApi>}} [o]
 */
export function openAccounts(overlaysEl, { api = createAccountsApi(), devicesApi = createDevicesApi() } = {}) {
  return openModal(overlaysEl, 'accounts', (close) => h(AccountsPanel, { api, devicesApi, onClose: close }))
}
