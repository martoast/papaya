// What every row of one timeline shares, passed once through context so no
// long-lived handler closes over the thread's items (14.12).

import { createContext } from 'preact'

/**
 * @typedef {object} TimelineContext
 * @property {ReturnType<import('../store.js').createStore>} store
 * @property {string} threadId
 * @property {(key: string) => void} toggle          opens or closes a fold, group or subagent
 * @property {(id: string) => boolean} isFresh       true once for an item that arrived after the first paint
 * @property {((id: string) => Promise<object>)|null} loadItem  fetches a body left out of the snapshot
 * @property {ReturnType<import('../requests/ui.js').createRequestsUi>|null} requestsUi
 * @property {(() => string)|null} takeDraft  takes the composer's text (feedback for Deny or Keep planning)
 * @property {((text: string, from?: Element) => void)|null} putBack  puts a message that was not sent back in the composer
 * @property {string} [mediaBase]  a shared chat's media path on this hub (shared/): its files are fetched under it
 */

/** @type {import('preact').Context<TimelineContext|null>} */
export const TimelineCtx = createContext(null)
