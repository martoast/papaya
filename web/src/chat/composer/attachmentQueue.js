// One upload queue per page (per chat socket), shared by the composer (which
// adds and shows the tiles) and the outbox (whose refused sends give theirs
// back): attachments survive leaving a chat and coming back.
import { createAttachments, limitsFrom } from './attachments.js'
import { prepareImage } from './imagePrep.js'

const queues = new WeakMap()

/** The page's attachment queue for this socket. */
export function attachmentQueue(socket) {
  let q = queues.get(socket)
  if (!q) {
    q = createAttachments({ prepare: prepareImage, limits: () => limitsFrom(socket.capabilities?.()) })
    queues.set(socket, q)
  }
  return q
}
