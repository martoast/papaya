// After a person session is minted elsewhere on the page (Settings >
// Devices), every chat connection reconnects and its NEW hello says whether
// approving is on. This is that step, framework-free: it reports how many
// connections there are (onCount), refreshes each, and reports the first new
// hello (onHello). It returns a cancel that removes every listener still
// waiting; the asker calls it once answered, on its own timeout, and when it
// goes away, so retries during an outage never pile up listeners.

/**
 * @param {Iterable<{connection: {refresh: () => void}, socket: {capabilities?: () => object, watchCapabilities: (fn: Function) => () => void}}>} connections
 * @param {{onCount?: (n: number) => void, onHello?: (approval: string) => void}} [d]
 * @returns {() => void} cancel
 */
export function refreshForSession(connections, d = {}) {
  // Only an open connection can answer now. One that is not open is only
  // asked to reconnect: its next hello carries the new session anyway.
  const all = [...connections]
  const list = all.filter(({ socket }) => (socket.state ?? 'open') === 'open')
  for (const { connection, socket } of all) if (!list.some((c) => c.socket === socket)) connection.refresh()
  d.onCount?.(list.length)
  const offs = new Set()
  let over = false
  const cancel = () => {
    over = true
    for (const off of offs) off()
    offs.clear()
  }
  for (const { connection, socket } of list) {
    // Already without a hello (closed): its next hello is the new one.
    const now = socket.capabilities?.() ?? {}
    let closedOnce = !now.approval && !now.approveHere
    const off = socket.watchCapabilities((caps) => {
      if (over) return
      // The first change is the old connection's capabilities clearing; the
      // hello of the new connection follows.
      if (!caps.approval && !caps.approveHere) {
        closedOnce = true
        return
      }
      if (!closedOnce) return
      // The first new hello answers; nothing else is waited for.
      cancel()
      d.onHello?.(caps.approval ?? (caps.approveHere ? 'here' : 'other_device'))
    })
    offs.add(off)
    connection.refresh()
  }
  return cancel
}
