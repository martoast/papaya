// A chat's last settled state, kept in this browser (IndexedDB), so a cold
// launch or a chat not in memory paints at once and then catches up (T3:
// MobileEnvironmentCache / IndexedDB + afterSequence). Rules (Henry):
// - per browser only; nothing the hub marks withheld is kept;
// - saved when a run settles, not while streaming, and not while the person
//   scrolls; at most 4 MB per chat, the 20 most recent chats;
// - a chat's copy goes when it is deleted or its machine is quarantined;
// - every read and write is guarded: a blocked store just means a cold open.
// The cached copy only paints a chat the store has nothing for; the hub's own
// snapshot or events then replace it as usual.

// OFF (Sol, review of 54fc9b6, blocking 1 and 2): no transcript is kept in
// the browser. Every load deletes the database earlier builds left (purge);
// every read and write below does nothing. The in-memory pages and
// load-on-press stay. A redesign (speculative paint kept separate and
// read-only until a fresh authorised snapshot replaces it, identity- and
// eligibility-checked reads, a byte limit with atomic eviction, never a
// replay base) comes only after Sol agrees its design note.
export const ENABLED = false

const DB = 'papaya-chat-cache'
const STORE = 'threads'
export const MAX_CHARS = 4_000_000
export const KEEP = 20

const withheld = (x) => !!(x && (x.withheld === true || x.payload?.withheld === true))

/**
 * The record to keep for a thread's state, or null when it must not be kept
 * (nothing settled yet, still running or streaming, quarantined, withheld,
 * too big).
 * @returns {{id: string, savedAt: number, seq: number, chars: number, frame: object}|null}
 */
export function toRecord(state, now = Date.now()) {
  if (!state?.thread || state.closed || !Number.isFinite(state.seq)) return null
  const t = state.thread
  if (withheld(t)) return null
  if (t.attention?.kind === 'quarantined') return null
  if (['running', 'starting', 'stopping', 'waiting'].includes(t.status)) return null
  if (state.overlays && Object.keys(state.overlays).length) return null
  if ((state.runs ?? []).some((r) => r.status === 'running' || r.status === 'starting' || r.status === 'queued')) return null
  const frame = {
    type: 'thread.snapshot',
    threadId: state.threadId,
    seq: state.seq,
    thread: t,
    runs: state.runs ?? [],
    items: (state.items ?? []).filter((i) => !withheld(i)),
    // Pending requests are live state: never painted from a copy.
    requests: [],
    historyCursor: state.historyCursor ?? null,
  }
  const chars = JSON.stringify(frame).length
  if (chars > MAX_CHARS) return null
  return { id: state.threadId, savedAt: now, seq: state.seq, chars, frame }
}

// The record beside the copies that says whose they are.
const WHO = '__who'

/** Which records to drop to keep the newest `keep` (never the owner record). */
export function overflow(records, keep = KEEP) {
  return [...records].filter((r) => r.id !== WHO).sort((a, b) => b.savedAt - a.savedAt).slice(keep).map((r) => r.id)
}

/**
 * Whether the copies must all go for this login: they were written under
 * another one (a different person on this browser). An unknown login decides
 * nothing; the first known login is just recorded.
 */
export const mismatch = (stored, login) => !!(login && stored && stored !== login)

/** Drops every copy (Settings › Clear saved chats, a new login, a revoked device). */
export function clearAll() {
  if (!ENABLED) return purge()
  return tx('readwrite', (s) => s.clear())
}

/** Deletes the whole database (every load while the cache is off). Never throws. */
export function purge() {
  return new Promise((resolve) => {
    try {
      const req = globalThis.indexedDB?.deleteDatabase(DB)
      if (!req) return resolve(false)
      req.onsuccess = () => resolve(true)
      req.onerror = () => resolve(false)
      // Another tab of an older build holds it open: deleted once it closes.
      req.onblocked = () => resolve(false)
    } catch {
      resolve(false)
    }
  })
}

/** Records whose copies these are; a different login clears them first. */
export async function owner(login) {
  if (!ENABLED || !login) return false
  const rec = await tx('readonly', (s) => s.get(WHO))
  if (mismatch(rec?.login, login)) await clearAll()
  if (rec?.login !== login) await tx('readwrite', (s) => s.put({ id: WHO, login, savedAt: 0 }))
  return mismatch(rec?.login, login)
}

let dbp = null
function db() {
  if (!ENABLED) return Promise.resolve(null) // never opened (opening would create it again)
  if (dbp) return dbp
  dbp = new Promise((resolve) => {
    try {
      const req = globalThis.indexedDB?.open(DB, 1)
      if (!req) return resolve(null)
      req.onupgradeneeded = () => req.result.createObjectStore(STORE, { keyPath: 'id' })
      req.onsuccess = () => resolve(req.result)
      req.onerror = () => resolve(null)
      req.onblocked = () => resolve(null)
    } catch {
      resolve(null)
    }
  })
  return dbp
}

function tx(mode, run) {
  return db().then(
    (d) =>
      new Promise((resolve) => {
        if (!d) return resolve(null)
        try {
          const t = d.transaction(STORE, mode)
          const out = run(t.objectStore(STORE))
          t.oncomplete = () => resolve(out?.result ?? null)
          t.onerror = () => resolve(null)
          t.onabort = () => resolve(null)
        } catch {
          resolve(null)
        }
      }),
  )
}

/** The kept snapshot frame of a thread, or null. */
export async function load(threadId) {
  if (!ENABLED) return null
  const rec = await tx('readonly', (s) => s.get(threadId))
  return rec?.frame ?? null
}

/** Keeps a thread's state (when it may be kept), then trims to the newest KEEP. */
export async function save(state) {
  if (!ENABLED) return false
  const rec = toRecord(state)
  if (!rec) return false
  await tx('readwrite', (s) => s.put(rec))
  const all = (await tx('readonly', (s) => s.getAll())) ?? []
  const drop = overflow(all)
  if (drop.length) await tx('readwrite', (s) => drop.forEach((id) => s.delete(id)))
  return true
}

/** Drops a thread's copy (deleted, quarantined, refused). */
export function forget(threadId) {
  if (!ENABLED) return Promise.resolve(null)
  return tx('readwrite', (s) => s.delete(threadId))
}

/**
 * Paints a thread from its copy when the store has nothing for it yet.
 * @param {{selectThreadState: Function, apply: Function}} store
 */
export async function paint(store, threadId) {
  if (!ENABLED || store.selectThreadState(threadId)) return false
  const frame = await load(threadId)
  // Checked again: the hub's own snapshot may have arrived while reading.
  if (!frame || store.selectThreadState(threadId)) return false
  store.apply(frame)
  return true
}
