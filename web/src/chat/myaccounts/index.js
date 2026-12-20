// Settings > Your accounts, opened from the menu (everyone). Loaded only when opened.

import { h } from 'preact'
import { openModal } from '../devices/index.js'
import { MyAccountsPanel } from './MyAccounts.jsx'
import '../devices/devices.css'

/** Opens the panel over the page; resolves when it closes. */
export function openMyAccounts(overlaysEl) {
  return openModal(overlaysEl, 'my-accounts', (close) => h(MyAccountsPanel, { onClose: close }))
}
