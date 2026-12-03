// The chat's connection, in one place and one phrase (14.3, 14.9; T3 18.4:
// transient states replace the header's subtitle). Pure, tested in Node.

/**
 * @param {string} phase  the chat connection's phase: open, connecting, reconnecting, unreachable
 * @param {boolean} loaded  the thread's snapshot has arrived
 * @param {boolean} synced  the hub says the thread is caught up (or it is closed)
 * @returns {string|null}
 */
export function connectionState(phase, loaded, synced) {
  if (phase === 'unreachable') return 'Offline'
  if (phase === 'reconnecting' || phase === 'connecting') return loaded ? 'Reconnecting…' : 'Loading messages…'
  if (!loaded) return 'Loading messages…'
  if (!synced) return 'Syncing messages…'
  return null
}
