// Replying to one message (Alex, 2026-12-23, as WhatsApp's): what the
// composer of each chat is replying to, and how a message is quoted. Kept for
// the page's life. The hub reads the message itself when the reply is sent
// (internal/threads/reply.go); what is here is only shown.

const str = (v) => (typeof v === 'string' ? v : '')
const SHOWN = 300

/** Markdown as one plain line. */
export function plainLine(text) {
  return str(text)
    .slice(0, SHOWN * 4)
    .replace(/```[a-z]*\n?/gi, ' ')
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/^\s{0,3}(#{1,6}|>|[-*+]|\d+\.)\s+/gm, '')
    .replace(/(\*\*|__|~~|`)/g, '')
    .replace(/\s+/g, ' ')
    .trim()
    .slice(0, SHOWN)
}

const kindOf = (f) => (/^(image|video|audio)\//.exec(str(f?.mime))?.[1] ?? (f ? 'file' : ''))

/**
 * How an item is quoted: {itemId, from, name, text, file}, or null for one
 * that cannot be replied to (work rows, notices, an answer still streaming).
 */
export function quoteOf(entry) {
  if (!entry?.id || entry.overlay || entry.streaming) return null
  const p = entry.payload ?? {}
  let q = null
  if (entry.type === 'user_message' && !p.removed) {
    const s = p.sender
    const own = !s || !s.kind || s.kind === 'human'
    q = { from: own ? 'person' : 'other', name: own ? '' : str(s.name) || 'Papaya', text: str(p.text), file: p.attachments?.[0] ?? null }
  } else if (entry.type === 'assistant_message') q = { from: 'agent', name: '', text: str(p.text), file: null }
  else if (entry.type === 'media' && p.file) q = { from: 'agent', name: '', text: str(p.caption), file: p.file }
  if (!q || (!q.text.trim() && !q.file)) return null
  return { itemId: entry.id, ...q }
}

/** The two lines of a quote. agent: the name of the chat's own agent. */
export function quoteWords(q, agent = 'Assistant') {
  const kind = kindOf(q?.file)
  return {
    who: q?.from === 'person' ? 'You' : q?.from === 'other' ? str(q.name) || 'Another agent' : agent,
    text: plainLine(q?.text) || (kind === 'image' ? 'Photo' : kind === 'video' ? 'Video' : kind === 'audio' ? 'Audio' : str(q?.file?.name) || 'File'),
    kind,
  }
}

const current = new Map() // threadId -> quote
const listeners = new Map()

export const replies = {
  get: (threadId) => current.get(threadId) ?? null,
  set(threadId, quote) {
    if (quote) current.set(threadId, quote)
    else current.delete(threadId)
    for (const fn of [...(listeners.get(threadId) ?? [])]) fn()
  },
  /** A message that was not sent: its quote comes back, unless another was chosen since. */
  restore(threadId, quote) {
    if (quote && !current.has(threadId)) replies.set(threadId, quote)
  },
  subscribe(threadId, fn) {
    if (!listeners.has(threadId)) listeners.set(threadId, new Set())
    listeners.get(threadId).add(fn)
    return () => listeners.get(threadId)?.delete(fn)
  },
}

// ---- the swipe (touch) ----

/** How far a swipe goes before letting go replies, and how far the row follows. */
export const ARM = 56
export const PULL = 84

/** What a touch that moved by (dx, dy) is: 'swipe', 'scroll', or null while unclear. */
export function gestureOf(dx, dy) {
  if (Math.abs(dy) > 10 && Math.abs(dy) >= Math.abs(dx)) return 'scroll'
  if (dx < -10) return 'scroll' // only to the right, as WhatsApp's
  if (dx > 12 && dx > 1.6 * Math.abs(dy)) return 'swipe'
  return null
}

/** Where the row is drawn for a finger dx away: with it at first, then heavier. */
export const pulled = (dx) => (dx <= 0 ? 0 : dx <= ARM ? dx : Math.min(PULL, ARM + (dx - ARM) * 0.35))
