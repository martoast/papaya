// A chat's attachments, as T3's (its composer-attachment-uploads and
// attachmentUploadQueue): a file uploads the moment it is picked (pasted,
// dropped), three at a time, each with its own state: preparing (an image
// being fitted to the hub's limits), uploading (with progress), ready (the
// hub's AttachmentRef), or failed (its reason; tap to retry). A send waits
// for the uploads still running and is blocked only by a failed one.
//
// Against the hub's contract (chat-attach, docs/chat/progress/attachments.md):
// POST /api/threads/{id}/attachments, multipart, one file part (and
// kind=image), same-origin with cookies, answers 201 {id, name, mime, size,
// kind} or a refusal {error, code}; message.send names the ids; the hello
// says attachments and its limits. Images only in this release
// (limits.files false): a file gets a tile that says so and never uploads.
// The page's own copy of the limits is only a first check: the hub decides.

export const CONCURRENCY = 3

/** The hub's limits, from the hello (missing fields: the hub's defaults). */
export function limitsFrom(caps) {
  const l = caps?.limits ?? {}
  return {
    maxAttachments: l.maxAttachments ?? 100,
    maxImageBytes: l.maxImageBytes ?? 3_500_000,
    maxImageEdge: l.maxImageEdge ?? 2048,
    maxThreadBytes: l.maxThreadBytes ?? 256 * 1024 * 1024,
    files: l.files === true,
    maxFileBytes: l.maxFileBytes ?? 50 * 1024 * 1024,
    maxMessageFiles: l.maxMessageFiles ?? 100 * 1024 * 1024,
    imageTypes: Array.isArray(l.imageTypes) && l.imageTypes.length ? l.imageTypes : ['image/png', 'image/jpeg'],
  }
}

// Images the page converts before upload (to JPEG, or PNG with transparency),
// when the hub does not take them as they are: a GIF goes as its first frame,
// still (the hub refuses GIF for now, 415 gif).
const CONVERTED = ['image/heic', 'image/heif', 'image/webp', 'image/avif', 'image/bmp', 'image/gif']

/** "image" when the page sends it as an image (converted if need be), else "file". */
export function kindOf(file, limits) {
  const t = String(file?.type || '').toLowerCase()
  if (limits.imageTypes.includes(t) || CONVERTED.includes(t)) return 'image'
  if (/\.(heic|heif)$/i.test(file?.name || '')) return 'image' // iOS may leave the type empty
  return 'file'
}

/** What the picker offers: images (with the ones converted here) while files are off. */
export function pickerAccept(limits) {
  return limits.files ? undefined : [...limits.imageTypes, ...CONVERTED, '.heic', '.heif'].join(',')
}

export const FILES_OFF = 'Files are not supported yet; only images can be attached.'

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
    if (kind === 'file' && limits.files) {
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
  too_large: 'It is over 3.5 MB, the most an image can be.',
  empty: 'It is empty.',
  files_off: FILES_OFF,
  webp: 'WebP images are not taken yet; send it as PNG or JPEG.',
  gif: 'GIFs are not taken yet; send it as PNG or JPEG.',
  not_an_image: 'It is not an image the agent can read.',
  type_mismatch: 'Its contents are not the kind of image its name says.',
  bad_image: 'The image cannot be read.',
  image_size: 'The image is too large in pixels.',
  svg_not_image: 'SVG drawings cannot be sent as images.',
  heic: 'HEIC photos must be converted first; this browser could not.',
  quota: 'This chat (or Papaya) has no room for more attachments.',
  bad_request: 'The upload was not accepted.',
  unavailable: 'Papaya is busy or attachments are off right now; try again.',
  forbidden: 'You may not attach images to this chat.',
  not_found: 'This chat is gone, or you can no longer see it.',
}

/** A failed upload's reason, in words. */
export function refusalWords(status, code, message) {
  if (status === 0) return 'Papaya could not be reached; try again.'
  return CODE_WORDS[code] || message || `The upload failed (${status}).`
}

/** Whether trying the same upload again can work (not reached, busy, switched off). */
export function retryable(status, code) {
  if (code === 'quota' || status === 507) return false // no room: trying again cannot help
  return status === 0 || status === 429 || status >= 500 || code === 'unavailable'
}

const busy = (a) => a.status === 'queued' || a.status === 'preparing' || a.status === 'uploading'

/** Whether a message may be sent now, must wait, or is blocked (by a failed upload). */
export function sendState(items) {
  if (items.some((a) => a.status === 'failed' || a.status === 'stale')) return 'blocked'
  if (items.some(busy)) return 'wait'
  return 'ready'
}

const previewOf = (file) => {
  try {
    return file instanceof Blob ? URL.createObjectURL(file) : ''
  } catch {
    return ''
  }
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
  const held = new Map() // ref id -> the item it was sent from (its blob), until the send is accepted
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
      set(threadId, k, { status: 'failed', retryable: false, error: String(e?.message || e || 'The image could not be prepared.') })
      return
    }
    if (!items(threadId).some((a) => a.key === k)) return // removed meanwhile
    set(threadId, k, { status: 'uploading', progress: 0, size: file.size })
    const { status, body } = await upload(threadId, file, item.kind, (p) => set(threadId, k, { progress: p }))
    if (!items(threadId).some((a) => a.key === k)) return
    if (status >= 200 && status < 300 && body?.id) set(threadId, k, { status: 'ready', progress: 1, ref: body })
    else set(threadId, k, { status: 'failed', retryable: retryable(status, body?.code), error: refusalWords(status, body?.code, body?.error) })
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
      const added = accepted.map((file) => {
        const kind = kindOf(file, lim)
        // A file while files are off: a tile that says so (remove it to send), never uploaded.
        const off = kind === 'file' && !lim.files
        return {
          key: key(),
          file,
          name: file.name || 'file',
          size: file.size,
          kind,
          status: off ? 'failed' : 'queued',
          retryable: !off,
          progress: 0,
          ref: null,
          error: off ? FILES_OFF : '',
          preview: kind === 'image' ? previewOf(file) : '',
        }
      })
      byThread.set(threadId, [...items(threadId), ...added])
      notify(threadId)
      for (const a of added) if (a.status === 'queued') enqueue(threadId, a.key)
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
      if (!items(threadId).find((a) => a.key === k)?.retryable) return
      set(threadId, k, { status: 'queued', error: '', progress: 0 })
      enqueue(threadId, k)
    },
    list: items,
    /** Resolves when no upload of the thread is running (each settled ready or failed). */
    settled(threadId) {
      return new Promise((resolve) => {
        const check = () => {
          if (!items(threadId).some(busy)) {
            off()
            resolve(items(threadId))
          }
        }
        const off = this.subscribe(threadId, check)
        check()
      })
    },
    /**
     * Takes the ready refs for a send and empties the thread's list. The
     * items (their blobs) are held until the send is accepted (release) or
     * refused (restore), so nothing the person picked disappears.
     */
    take(threadId) {
      const ready = items(threadId).filter((a) => a.status === 'ready' && a.ref?.id)
      for (const a of ready) held.set(a.ref.id, a)
      for (const a of items(threadId)) if (a.preview && !ready.includes(a)) URL.revokeObjectURL?.(a.preview)
      byThread.set(threadId, [])
      notify(threadId)
      return ready.map((a) => a.ref)
    },
    /** The send carrying these refs was accepted: their blobs go. */
    release(refs = []) {
      for (const r of refs) {
        const a = held.get(r?.id)
        if (a?.preview) URL.revokeObjectURL?.(a.preview)
        held.delete(r?.id)
      }
    },
    /**
     * A refused send's images come back as tiles, in front of anything added
     * since: ready (their uploads still stand), or, for the ids in stale (the
     * hub no longer takes them: not_found, conflict), "Upload again" — from
     * the kept blob, or picked again when the page no longer has it.
     */
    restore(threadId, refs = [], stale = []) {
      const back = refs
        .filter((r) => r?.id)
        .map((r) => {
          const a = held.get(r.id)
          held.delete(r.id)
          const gone = stale.includes(r.id)
          return {
            key: key(),
            file: a?.file ?? null,
            name: a?.name ?? r.name ?? 'image',
            size: a?.size ?? r.size ?? 0,
            kind: a?.kind ?? r.kind ?? 'image',
            status: gone ? 'stale' : 'ready',
            retryable: false,
            progress: gone ? 0 : 1,
            ref: gone ? null : r,
            error: gone ? (a?.file ? 'Upload it again to send it.' : 'Pick it again to send it.') : '',
            preview: a?.preview ?? '',
          }
        })
      if (!back.length) return
      byThread.set(threadId, [...back, ...items(threadId)])
      notify(threadId)
    },
    /** Uploads a stale tile again from its kept blob; false when there is none (pick it again). */
    reupload(threadId, k) {
      const a = items(threadId).find((x) => x.key === k)
      if (!a || a.status !== 'stale') return false
      if (!a.file) return false
      set(threadId, k, { status: 'queued', error: '', progress: 0, ref: null, retryable: true })
      enqueue(threadId, k)
      return true
    },
    subscribe(threadId, fn) {
      if (!listeners.has(threadId)) listeners.set(threadId, new Set())
      listeners.get(threadId).add(fn)
      return () => listeners.get(threadId)?.delete(fn)
    },
  }
}
