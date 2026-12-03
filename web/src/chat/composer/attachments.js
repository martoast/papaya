// A chat's attachments, as T3's (its composer-attachment-uploads and
// attachmentUploadQueue): a file uploads the moment it is picked (pasted,
// dropped), three at a time, each with its own state: preparing (an image
// being fitted to the hub's limits), uploading (with progress), ready (the
// hub's AttachmentRef), or failed (its reason; tap to retry). A send waits
// for the uploads still running and is blocked only by a failed one.
//
// Against the hub's contract (release-0.4 chat_attach.go): POST
// /api/threads/{id}/attachments, multipart, one file (and "kind"), answers
// 201 with {id, name, mime, size, kind, inline?} or a refusal {error, code};
// message.send names the ids; the hello says attachments and its limits.
// The page's own copy of the limits is only a first check: the hub decides.

export const CONCURRENCY = 3

/** The hub's limits, from the hello (missing fields: the hub's defaults). */
export function limitsFrom(caps) {
  const l = caps?.limits ?? {}
  return {
    maxAttachments: l.maxAttachments ?? 100,
    maxImageBytes: l.maxImageBytes ?? 3_500_000,
    maxImageEdge: l.maxImageEdge ?? 2048,
    maxFileBytes: l.maxFileBytes ?? 50 * 1024 * 1024,
    maxMessageFiles: l.maxMessageFiles ?? 100 * 1024 * 1024,
    imageTypes: Array.isArray(l.imageTypes) && l.imageTypes.length ? l.imageTypes : ['image/png', 'image/jpeg', 'image/webp', 'image/gif'],
  }
}

/** "image" when the page sends it as an image (after fitting), else "file". */
export function kindOf(file, limits) {
  const t = String(file?.type || '').toLowerCase()
  if (limits.imageTypes.includes(t)) return 'image'
  if (t === 'image/heic' || t === 'image/heif' || /\.(heic|heif)$/i.test(file?.name || '')) return 'image' // converted to JPEG first
  return 'file'
}

const mb = (n) => `${Math.round((n / 1024 / 1024) * 10) / 10} MB`

/**
 * Which picked files may be added to what is already attached: the rest
 * with their reason, in words.
 * @returns {{accepted: File[], refused: Array<{file: File, words: string}>}}
 */
export function planIntake(existing, files, limits) {
  const accepted = []
  const refused = []
  let count = existing.length
  let fileBytes = existing.filter((a) => a.kind === 'file').reduce((n, a) => n + (a.size || 0), 0)
  for (const file of files) {
    const kind = kindOf(file, limits)
    if (count >= limits.maxAttachments) {
      refused.push({ file, words: `At most ${limits.maxAttachments} attachments in one message.` })
      continue
    }
    if (!file.size) {
      refused.push({ file, words: `“${file.name}” is empty.` })
      continue
    }
    if (kind === 'file') {
      if (file.size > limits.maxFileBytes) {
        refused.push({ file, words: `“${file.name}” is ${mb(file.size)}; files can be up to ${mb(limits.maxFileBytes)}.` })
        continue
      }
      if (fileBytes + file.size > limits.maxMessageFiles) {
        refused.push({ file, words: `Files in one message can add up to ${mb(limits.maxMessageFiles)}.` })
        continue
      }
      fileBytes += file.size
    }
    count++
    accepted.push(file)
  }
  return { accepted, refused }
}

const CODE_WORDS = {
  too_large: 'It is over the size limit.',
  empty: 'It is empty.',
  not_an_image: 'It is not an image the agent can read.',
  type_mismatch: 'Its contents are not the kind of image its name says.',
  bad_image: 'The image cannot be read.',
  image_size: 'The image is too large in pixels.',
  svg_not_image: 'An SVG can only be sent as a file.',
  heic: 'HEIC photos must be converted first.',
  quota: 'This chat (or Papaya) has no room for more attachments.',
  bad_request: 'The upload was not accepted.',
  unavailable: 'Attachments are off or Papaya is busy; try again.',
  forbidden: 'You may not attach files to this chat.',
  not_found: 'This chat is gone.',
}

/** A failed upload's reason, in words. */
export function refusalWords(status, code, message) {
  if (status === 0) return 'Papaya could not be reached; tap to try again.'
  return CODE_WORDS[code] || message || `The upload failed (${status}).`
}

/** Whether a message may be sent now, must wait, or is blocked (by a failed upload). */
export function sendState(items) {
  if (items.some((a) => a.status === 'failed')) return 'blocked'
  if (items.some((a) => a.status === 'preparing' || a.status === 'uploading')) return 'wait'
  return 'ready'
}

let seq = 0
const key = () => `a${Date.now().toString(36)}${(seq++).toString(36)}`

/** The default transport: XHR, for upload progress. Resolves {status, body}. */
export function xhrUpload(threadId, file, kind, onProgress) {
  return new Promise((resolve) => {
    const form = new FormData()
    form.append('kind', kind)
    form.append('file', file, file.name)
    const x = new XMLHttpRequest()
    x.open('POST', `/api/threads/${encodeURIComponent(threadId)}/attachments`)
    x.withCredentials = true
    x.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total)
    x.onload = () => {
      let body = null
      try {
        body = JSON.parse(x.responseText)
      } catch {
        body = null
      }
      resolve({ status: x.status, body })
    }
    x.onerror = () => resolve({ status: 0, body: null })
    x.send(form)
  })
}

/**
 * Attachments for every chat on the page (they survive leaving a chat and
 * coming back), uploaded as soon as they are added.
 * @param {{upload?: Function, prepare?: Function, limits?: () => object}} o
 *   upload(threadId, file, kind, onProgress) -> {status, body}; prepare(file, limits) -> File (fitted image)
 */
export function createAttachments({ upload = xhrUpload, prepare = async (f) => f, limits = () => limitsFrom(null) } = {}) {
  const byThread = new Map() // threadId -> items
  const listeners = new Map()
  const running = new Set()
  const queue = []
  const items = (id) => byThread.get(id) ?? []
  const notify = (id) => {
    for (const fn of listeners.get(id) ?? []) fn()
  }
  const set = (id, k, patch) => {
    byThread.set(
      id,
      items(id).map((a) => (a.key === k ? { ...a, ...patch } : a)),
    )
    notify(id)
  }
  const pump = () => {
    while (running.size < CONCURRENCY && queue.length) {
      const job = queue.shift()
      if (!items(job.threadId).some((a) => a.key === job.key)) continue
      running.add(job.key)
      run(job).finally(() => {
        running.delete(job.key)
        pump()
      })
    }
  }
  const run = async ({ threadId, key: k }) => {
    const item = items(threadId).find((a) => a.key === k)
    if (!item) return
    const lim = limits()
    let file = item.file
    try {
      if (item.kind === 'image') {
        set(threadId, k, { status: 'preparing', error: '' })
        file = await prepare(item.file, lim)
      }
    } catch (e) {
      set(threadId, k, { status: 'failed', error: String(e?.message || e || 'The image could not be prepared.') })
      return
    }
    if (!items(threadId).some((a) => a.key === k)) return // removed meanwhile
    set(threadId, k, { status: 'uploading', progress: 0, size: file.size })
    const { status, body } = await upload(threadId, file, item.kind, (p) => set(threadId, k, { progress: p }))
    if (!items(threadId).some((a) => a.key === k)) return
    if (status >= 200 && status < 300 && body?.id) set(threadId, k, { status: 'ready', progress: 1, ref: body })
    else set(threadId, k, { status: 'failed', error: refusalWords(status, body?.code, body?.error) })
  }
  const enqueue = (threadId, k) => {
    queue.push({ threadId, key: k })
    pump()
  }
  return {
    /** Adds picked files; returns the refusals (words) for the ones not added. */
    add(threadId, files) {
      const lim = limits()
      const { accepted, refused } = planIntake(items(threadId), [...files], lim)
      const added = accepted.map((file) => ({
        key: key(),
        file,
        name: file.name || 'file',
        size: file.size,
        kind: kindOf(file, lim),
        status: 'queued',
        progress: 0,
        ref: null,
        error: '',
        preview: kindOf(file, lim) === 'image' && globalThis.URL?.createObjectURL ? URL.createObjectURL(file) : '',
      }))
      byThread.set(threadId, [...items(threadId), ...added])
      notify(threadId)
      for (const a of added) enqueue(threadId, a.key)
      return refused.map((r) => r.words)
    },
    remove(threadId, k) {
      const gone = items(threadId).find((a) => a.key === k)
      if (gone?.preview) URL.revokeObjectURL?.(gone.preview)
      byThread.set(
        threadId,
        items(threadId).filter((a) => a.key !== k),
      )
      notify(threadId)
    },
    retry(threadId, k) {
      set(threadId, k, { status: 'queued', error: '', progress: 0 })
      enqueue(threadId, k)
    },
    list: items,
    /** Resolves when no upload of the thread is running (each settled ready or failed). */
    settled(threadId) {
      return new Promise((resolve) => {
        const check = () => {
          if (sendState(items(threadId)) !== 'wait') {
            off()
            resolve(items(threadId))
          }
        }
        const off = this.subscribe(threadId, check)
        check()
      })
    },
    /** Takes the ready refs for a send and empties the thread's list. */
    take(threadId) {
      const refs = items(threadId)
        .filter((a) => a.status === 'ready')
        .map((a) => a.ref)
      for (const a of items(threadId)) if (a.preview) URL.revokeObjectURL?.(a.preview)
      byThread.set(threadId, [])
      notify(threadId)
      return refs
    },
    subscribe(threadId, fn) {
      if (!listeners.has(threadId)) listeners.set(threadId, new Set())
      listeners.get(threadId).add(fn)
      return () => listeners.get(threadId)?.delete(fn)
    },
  }
}
