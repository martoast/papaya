// A stateful stand-in for the hub's chat routes, for the production entry
// (src/chat/live.js): /api/capabilities with chat on, GET and POST
// /api/threads (internal/httpapi/chat_http.go), and /ws/chat (chat_ws.go)
// played through Playwright's routeWebSocket: hello, the shell, thread
// snapshots, and a message that runs and streams its answer.

export const ATTACH_LIMITS = { maxAttachments: 100, maxImageBytes: 3500000, maxImageEdge: 2048, maxInlineBytes: 20971520, maxThreadBytes: 268435456, unsentTtlSeconds: 86400, imageTypes: ['image/png', 'image/jpeg'], files: false }
export const HELLO = { login: 'owner@example.com', nodeRole: 'person', commandStatus: true, planMode: false, steer: false, queueEdit: false, attachments: false, approveHere: true, approval: 'here', deleteThread: true, models: ['default', 'opus', 'sonnet', 'haiku'] }

const T0 = 1764655200000

export function threadOf({ id, name = '', machine = 'hub', cwd = '/home/dev/projects/demo', model = 'default', permMode = 'auto', status = 'idle', lastSeq = 0 }) {
  return { id, owner: 'owner@example.com', name, title: '', machine, sshUser: 'dev', cwd, branch: '', agent: 'claude', model, permMode, nativeOpened: true, status, lastSeq, createdAt: T0, updatedAt: T0 }
}

/**
 * @param {import('@playwright/test').Page} page
 * @param {{machines?: object[], threads?: object[], createAnswers?: Array<{status: number, body: object}>, hello?: object}} o
 */
// The host picker's list (GET /api/hosts): a phone and a desktop with no
// account set up, the hub with one, and an offline laptop.
export const HOSTS = [
  { name: 'phone', fqdn: '', user: '', online: true, known: true },
  { name: 'desk', fqdn: '', user: '', online: true, known: true },
  { name: 'hub', fqdn: '', user: 'dev', online: true, known: true },
  { name: 'laptop', fqdn: '', user: 'dev', online: false, known: true },
]

export async function liveHub(page, { machines = HOSTS.map((h) => ({ name: h.name, online: h.online })), hosts = HOSTS, threads = [], createAnswers = [], hello = HELLO, linkedTerminal = true, deleteAccepted = false, deleteOff = false, snapshotDelay = 0, uploadDelay = 0, uploadRefuse = {}, home = null, phoneTab = 'chats' } = {}) {
  const hub = { sessions: 0, helloCount: 0, threads: threads.map((t) => ({ ...t })), items: new Map(), runs: new Map(), requests: new Map(), creates: [], commands: [], sockets: new Set(), shellSeq: 1, hello }
  const json = (route, status, body) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
  // Home (home/HomeView.jsx): what the hub's GET /api/chat/home answers; a
  // test may change it (hub.home) or count the loads (hub.homeLoads).
  hub.home = home
  // The page lands on Home; a test about the other places opens on Chats
  // (a desktop: the chat list beside the rail; a phone: its Chats screen)
  // unless it asks otherwise (phoneTab: null for the real landing).
  if (phoneTab) await page.addInitScript((t) => { window.__papayaPhoneTab = t }, phoneTab)
  hub.shellDelay = 0
  hub.homeLoads = 0
  hub.silentSends = new Set() // thread ids whose message.send is never acked
  hub.silenced = new Set() // the client ids of those sends
  hub.itemBeforeAck = new Set() // thread ids whose committed message arrives before the ack
  hub.doneDetails = {} // id -> what GET /api/chat/home/done/{id} answers
  await page.route('**/api/chat/home/done/*', (route) => {
    const id = decodeURIComponent(new URL(route.request().url()).pathname.split('/').pop())
    const d = hub.doneDetails[id]
    return d ? json(route, 200, d) : json(route, 404, { error: 'no such finished item' })
  })
  await page.route('**/api/chat/home', (route) => {
    hub.homeLoads++
    return json(route, 200, hub.home ?? { at: Date.now(), conductorId: '', brief: null, needs: [], moving: [], stuck: [], done: [] })
  })

  await page.route('**/api/capabilities', async (route) => {
    const u = new URL(route.request().url())
    u.hostname = '127.0.0.1'
    const res = await route.fetch({ url: u.toString() })
    json(route, 200, { ...(await res.json()), chat: true, ...(linkedTerminal ? { linkedTerminal: true } : {}) })
  })
  // This browser is enrolled. "Confirm it is you" mints a session: every
  // connection opened after it gets a hello that says approving is on here.
  await page.route('**/api/chat/devices', (route) =>
    json(route, 200, { devices: [{ nodeId: 'nSELF', label: 'This browser', role: 'person', enrolledBy: 'owner@example.com', enrolledAt: T0 }], self: { nodeId: 'nSELF', enrolled: true, worker: false } }),
  )
  await page.route('**/api/chat/session', (route) => {
    hub.sessions++
    hub.hello = { ...hub.hello, approveHere: true, approval: 'here' }
    return json(route, 200, { expiresAt: Date.now() + 12 * 3600_000 })
  })

  const toShell = (frame) => {
    for (const ws of hub.sockets) if (ws.shell) ws.send(JSON.stringify(frame))
  }
  const toThread = (threadId, frame) => {
    for (const ws of hub.sockets) if (ws.threads.has(threadId)) ws.send(JSON.stringify(frame))
  }
  const seqOf = new Map()
  const event = (threadId, kind, payload) => {
    const seq = (seqOf.get(threadId) ?? 0) + 1
    seqOf.set(threadId, seq)
    const t = hub.threads.find((x) => x.id === threadId)
    if (t) t.lastSeq = seq
    if (kind === 'item') {
      const list = hub.items.get(threadId) ?? []
      const at = list.findIndex((i) => i.id === payload.id)
      if (at >= 0) list[at] = payload
      else list.push(payload)
      hub.items.set(threadId, list)
    }
    if (kind === 'run') {
      const list = hub.runs.get(threadId) ?? []
      const at = list.findIndex((r) => r.id === payload.id)
      if (at >= 0) list[at] = payload
      else list.push(payload)
      hub.runs.set(threadId, list)
    }
    if (kind === 'thread' && t) Object.assign(t, payload)
    toThread(threadId, { type: 'thread.event', threadId, seq, event: { kind, payload: kind === 'thread' ? { ...t } : payload } })
  }
  const shellThread = (t) => {
    hub.shellSeq++
    toShell({ type: 'shell.thread', seq: hub.shellSeq, thread: { ...t } })
  }
  hub.event = event
  // The shell drops a chat (deleted, or its machine taken away).
  hub.dropFromShell = (id) => {
    hub.threads = hub.threads.filter((t) => t.id !== id)
    hub.shellSeq++
    toShell({ type: 'shell.removed', seq: hub.shellSeq, threadId: id })
  }

  await page.route('**/api/hosts', (route) => json(route, 200, hosts))
  // A chat's own terminal (POST /api/sessions {thread}, the hub's route on
  // chat-infra-termcwd): a real terminal on the dev server's test machine,
  // returned with the thread, host, user and folder the hub resolves. The
  // session list says which thread each belongs to.
  hub.chatTerminals = new Map() // session id -> {thread, host, user, cwd}
  hub.sessionCalls = []
  await page.route('**/api/sessions', async (route) => {
    const req = route.request()
    const u = new URL(req.url())
    u.hostname = '127.0.0.1'
    if (req.method() === 'POST') {
      const body = req.postDataJSON()
      hub.sessionCalls.push(['POST', body])
      if (!body.thread) return route.fallback()
      const t = hub.threads.find((x) => x.id === body.thread)
      const res = await route.fetch({ url: u.toString(), postData: JSON.stringify({ host: 'devbox-1', cols: body.cols, rows: body.rows }), headers: { ...req.headers(), 'content-type': 'application/json' } })
      const session = await res.json()
      const extra = { thread: body.thread, host: 'hub', user: t?.sshUser || 'dev', cwd: t?.cwd || '/home/dev' }
      hub.chatTerminals.set(session.id, extra)
      return json(route, 201, { ...session, ...extra })
    }
    if (req.method() === 'GET') {
      const res = await route.fetch({ url: u.toString() })
      const list = await res.json()
      return json(route, 200, list.map((x) => (hub.chatTerminals.has(x.id) ? { ...x, ...hub.chatTerminals.get(x.id) } : x)))
    }
    return route.fallback()
  })
  await page.route('**/api/sessions/*', (route) => {
    if (route.request().method() === 'DELETE') hub.sessionCalls.push(['DELETE', new URL(route.request().url()).pathname.split('/').pop()])
    return route.fallback()
  })

  // Attachments (release-0.4 chat_attach.go): POST
  // /api/threads/{id}/attachments, multipart (kind + file), 201 with an
  // AttachmentRef or a refusal {error, code}; GET /api/attachments/{id}
  // answers the bytes. uploadRefuse maps a file name to a refusal code (or
  // to 'network' to drop the connection); uploadDelay holds each answer.
  hub.uploads = [] // {threadId, id, name, mime, size, kind}
  hub.uploadRefuse = { ...uploadRefuse } // a test may change it (the connection comes back)
  hub.uploadBytes = new Map()
  hub.sendRefusals = []
  await page.route('**/api/threads/*/attachments', async (route) => {
    const req = route.request()
    if (req.method() !== 'POST') return route.fallback()
    const threadId = decodeURIComponent(new URL(req.url()).pathname.split('/').at(-2))
    const buf = req.postDataBuffer() ?? Buffer.alloc(0)
    const text = buf.toString('latin1')
    const kind = /name="kind"\r\n\r\n([a-z]+)/.exec(text)?.[1] ?? ''
    const head = /name="file"; filename="([^"]*)"\r\nContent-Type: ([^\r]*)\r\n\r\n/.exec(text)
    const name = head?.[1] ?? ''
    const mime = head?.[2] ?? 'application/octet-stream'
    const start = head ? head.index + head[0].length : 0
    const end = text.lastIndexOf('\r\n--')
    const bytes = buf.subarray(start, end > start ? end : buf.length)
    if (uploadDelay) await new Promise((r) => setTimeout(r, uploadDelay))
    const refuse = hub.uploadRefuse[name]
    // Images only (limits.files false); WebP refused (chat-attach contract).
    if (!refuse && (kind === 'file' || !/^image\/(png|jpeg)$/.test(mime))) {
      const code = mime === 'image/webp' ? 'webp' : mime === 'image/gif' ? 'gif' : mime.startsWith('image/') ? 'not_an_image' : 'files_off'
      return json(route, 415, { error: `refused: ${code}`, code })
    }
    if (refuse === 'network') return route.abort('connectionreset')
    const STATUS = { quota: 507, too_large: 413, image_size: 422, unavailable: 503, not_found: 404, forbidden: 403, bad_request: 400, empty: 400 }
    if (refuse) return json(route, STATUS[refuse] ?? 415, { error: `refused: ${refuse}`, code: refuse })
    if (!hub.threads.some((t) => t.id === threadId)) return json(route, 404, { error: 'not found', code: 'not_found' })
    const ref = { id: `att_${hub.uploads.length + 1}`, name, mime, size: bytes.length, kind: 'image' }
    hub.uploads.push({ threadId, ...ref })
    hub.uploadBytes.set(ref.id, { mime, bytes: Buffer.from(bytes) })
    return json(route, 201, ref)
  })
  await page.route('**/api/attachments/*', (route) => {
    const id = decodeURIComponent(new URL(route.request().url()).pathname.split('/').pop())
    const got = hub.uploadBytes.get(id)
    if (!got) return route.fulfill({ status: 404, body: '' })
    hub.downloads = (hub.downloads ?? 0) + 1
    return route.fulfill({ status: 200, contentType: got.mime, headers: { 'cache-control': 'no-store', 'x-content-type-options': 'nosniff' }, body: got.bytes })
  })

  // DELETE /api/threads/{id} (chat-core-b11): 204; the shell drops it and an
  // open subscription closes with not_found.
  hub.deletes = []
  await page.route('**/api/threads/*', async (route) => {
    const req = route.request()
    if (req.method() !== 'DELETE') return route.fallback()
    const id = decodeURIComponent(new URL(req.url()).pathname.split('/').pop())
    hub.deletes.push(id)
    const at = hub.threads.findIndex((x) => x.id === id)
    if (at < 0) return json(route, 404, { error: 'not found' })
    // Deleting switched off on the hub (a page that still offers it is told so).
    if (deleteOff) return json(route, 403, { error: 'Deleting chats is switched off on this Papaya.', code: 'delete_off' })
    // Accepted, not finished (the machine's stop not yet confirmed): 202, and
    // the shell lists the thread with attention {kind: 'deleting'} until
    // hub.finishDelete(id).
    if (deleteAccepted) {
      const machine = hub.threads[at].machineName || hub.threads[at].machine
      await json(route, 202, { status: 'deleting', machine })
      hub.patch(id, { attention: { kind: 'deleting', text: `Deleting: waiting for ${machine}` } })
      return
    }
    hub.threads.splice(at, 1)
    await route.fulfill({ status: 204 })
    hub.shellSeq++
    toShell({ type: 'shell.removed', seq: hub.shellSeq, threadId: id })
    toThread(id, { type: 'thread.closed', threadId: id, code: 'not_found' })
  })

  // A deletion the hub accepted earlier now done: the shell drops it.
  hub.finishDelete = (id) => {
    const at = hub.threads.findIndex((x) => x.id === id)
    if (at >= 0) hub.threads.splice(at, 1)
    hub.shellSeq++
    toShell({ type: 'shell.removed', seq: hub.shellSeq, threadId: id })
    toThread(id, { type: 'thread.closed', threadId: id, code: 'not_found' })
  }

  // Drops every socket and holds new ones silent: the page shows reconnecting
  // until release() (which drops the held ones so they come back for real).
  hub.held = []
  hub.hold = () => {
    hub.holding = true
    for (const ws of [...hub.sockets]) ws.close()
  }
  hub.release = () => {
    hub.holding = false
    for (const ws of hub.held.splice(0)) ws.close()
  }

  // A new hello on every open socket (as the hub sends when a device's state changes).
  hub.sendHello = (caps) => {
    hub.hello = { ...hub.hello, ...caps }
    for (const ws of hub.sockets) ws.send(JSON.stringify({ type: 'hello', capabilities: hub.hello }))
  }

  // A change to a thread as the hub would send it: one shell.thread frame.
  hub.patch = (id, fields) => {
    const t = hub.threads.find((x) => x.id === id)
    for (const [k, v] of Object.entries(fields)) {
      if (v === undefined) delete t[k]
      else t[k] = v
    }
    shellThread(t)
  }

  await page.route('**/api/threads', async (route) => {
    const req = route.request()
    if (req.method() === 'GET') return json(route, 200, { seq: hub.shellSeq, threads: hub.threads, machines })
    const body = req.postDataJSON()
    hub.creates.push(body)
    const answer = createAnswers.shift()
    if (answer) return json(route, answer.status, answer.body)
    // Above auto needs an approving session (createThread, errFullNeedsApprover).
    if (body.permMode === 'full' && !hub.sessions) return json(route, 403, { error: 'full access needs an enrolled device with an active session' })
    // The hub resolves an empty folder to the account's home.
    const t = threadOf({ id: `t_new${hub.creates.length}`, name: body.name, machine: `node:${body.machine}`, cwd: body.cwd || '/home/dev', model: body.model, permMode: body.permMode })
    // Projects: the chat's project, and whether it is the project's lead.
    if (body.projectId) t.projectId = body.projectId
    if (body.projectLead) t.projectLead = true
    hub.threads.unshift(t)
    shellThread(t)
    return json(route, 201, t)
  })

  // What the hub keeps of the message a reply answers (internal/threads/reply.go).
  const replyOf = (threadId, itemId) => {
    const it = (hub.items.get(threadId) ?? []).find((x) => x.id === itemId)
    const p = it?.payload ?? {}
    return { itemId, from: it?.type === 'user_message' ? 'person' : 'agent', text: p.text ?? p.caption ?? '', ...(p.file ? { file: p.file } : {}) }
  }

  // One run per message: the user message, running, streamed text, the answer, completed.
  const run = async (threadId, command) => {
    const runs = hub.runs.get(threadId) ?? []
    const n = runs.length + 1
    const runId = `${threadId}:r${n}`
    const userId = `${threadId}/user:m${n}`
    const pos = n * 1000
    return {
      ack: { type: 'ack', clientId: command.clientId, ok: true, runId, itemId: userId },
      play: async () => {
        event(threadId, 'item', { id: userId, threadId, runId, pos, type: 'user_message', status: 'completed', payload: { text: command.text, intent: 'turn', sender: { kind: 'human', login: 'owner@example.com' }, ...(command.replyTo ? { replyTo: replyOf(threadId, command.replyTo) } : {}), ...(command.attachments?.length ? { attachments: command.attachments.map((id) => hub.uploads.find((u) => u.id === id)).filter(Boolean).map(({ threadId: _t, ...ref }) => ref) } : {}) }, updatedAt: T0 })
        event(threadId, 'run', { id: runId, threadId, ordinal: n, userItemId: userId, status: 'running', origin: 'human', hop: 0, requestedAt: T0, startedAt: T0 })
        event(threadId, 'thread', { status: 'running', activeRunId: runId })
        const textId = `claude:msg_${n}:text:0`
        const parts = ['Hello', 'Hello! How can I', 'Hello! How can I help today?']
        for (const [i, text] of parts.entries()) {
          await new Promise((r) => setTimeout(r, 120))
          toThread(threadId, { type: 'thread.stream', threadId, itemId: textId, itemType: 'assistant_message', runId, pos: pos + 100, rev: i + 1, text })
        }
        event(threadId, 'item', { id: textId, threadId, runId, pos: pos + 100, type: 'assistant_message', status: 'completed', payload: { text: parts.at(-1), final: true }, startedAt: T0, completedAt: T0 + 1, updatedAt: T0 + 1 })
        event(threadId, 'run', { id: runId, threadId, ordinal: n, userItemId: userId, status: 'completed', origin: 'human', hop: 0, requestedAt: T0, startedAt: T0, completedAt: T0 + 2000 })
        event(threadId, 'thread', { status: 'idle', activeRunId: '', lastLine: parts.at(-1) })
        const t = hub.threads.find((x) => x.id === threadId)
        if (t) shellThread(t)
      },
    }
  }

  await page.routeWebSocket('**/ws/chat', (ws) => {
    ws.shell = false
    ws.threads = new Set()
    hub.sockets.add(ws)
    ws.onClose(() => hub.sockets.delete(ws))
    hub.helloCount++
    // Held (a test keeps the page reconnecting): no hello until released.
    if (hub.holding) {
      hub.held.push(ws)
      return
    }
    ws.send(JSON.stringify({ type: 'hello', capabilities: hub.hello }))
    ws.onMessage(async (data) => {
      const cmd = JSON.parse(String(data))
      if (cmd.type === 'ping') {
        hub.pings = (hub.pings ?? 0) + 1
        if (!hub.silent) ws.send(JSON.stringify({ type: 'pong' }))
        return
      }
      if (cmd.type === 'shell.subscribe') {
        ws.shell = true
        // A test can hold the shell's first answer (a slow hub, a cold start).
        if (hub.shellDelay) await new Promise((r) => setTimeout(r, hub.shellDelay))
        ws.send(JSON.stringify({ type: 'shell.snapshot', seq: hub.shellSeq, threads: hub.threads, machines }))
        return
      }
      if (cmd.type === 'thread.subscribe') {
        hub.subscribes = (hub.subscribes ?? 0) + 1
        ws.threads.add(cmd.threadId)
        // A real hub over a phone's network answers after a round trip.
        if (snapshotDelay) await new Promise((r) => setTimeout(r, snapshotDelay))
        const t = hub.threads.find((x) => x.id === cmd.threadId)
        if (!t) {
          ws.send(JSON.stringify({ type: 'thread.closed', threadId: cmd.threadId, code: 'not_found' }))
          return
        }
        const seq = seqOf.get(cmd.threadId) ?? 0
        ws.send(JSON.stringify({ type: 'thread.snapshot', threadId: t.id, seq, thread: { ...t }, runs: hub.runs.get(t.id) ?? [], items: hub.items.get(t.id) ?? [], requests: hub.requests.get(t.id) ?? [] }))
        ws.send(JSON.stringify({ type: 'thread.synced', threadId: t.id, seq }))
        return
      }
      if (cmd.type === 'thread.unsubscribe') {
        ws.threads.delete(cmd.threadId)
        return
      }
      hub.commands.push(cmd)
      // What became of a silenced send: the hub has no receipt for it.
      if (cmd.type === 'command.status' && hub.silenced.has(cmd.clientId)) {
        ws.send(JSON.stringify({ type: 'command.status', clientId: cmd.clientId, state: 'none' }))
        return
      }
      if (cmd.type === 'message.send') {
        if (hub.silentSends.has(cmd.threadId)) {
          hub.silenced.add(cmd.clientId) // never acked: its outcome stays unknown
          return
        }
        // A test can queue refusals: {code, error, attachments?}, one per send.
        const no = hub.sendRefusals?.shift()
        if (no) {
          ws.send(JSON.stringify({ type: 'ack', clientId: cmd.clientId, ok: false, ...no }))
          return
        }
        const r = await run(cmd.threadId, cmd)
        if (hub.itemBeforeAck?.has(cmd.threadId)) {
          // The committed message reaches the page before its ack (it can,
          // on a real hub): play's first events go out synchronously.
          r.play()
          ws.send(JSON.stringify(r.ack))
          return
        }
        ws.send(JSON.stringify(r.ack))
        r.play()
        return
      }
      // Settle / unsettle (chat-core-b11): conflict while it works or waits.
      if (cmd.type === 'thread.settle' || cmd.type === 'thread.unsettle') {
        const t = hub.threads.find((x) => x.id === cmd.threadId)
        if (cmd.type === 'thread.settle' && t && ['running', 'starting', 'waiting', 'stopping'].includes(t.status)) {
          ws.send(JSON.stringify({ type: 'ack', clientId: cmd.clientId, ok: false, code: 'conflict', error: 'stop it first' }))
          return
        }
        ws.send(JSON.stringify({ type: 'ack', clientId: cmd.clientId, ok: true }))
        if (t) {
          if (cmd.type === 'thread.settle') t.settledAt = Date.now()
          else delete t.settledAt
          shellThread(t)
        }
        return
      }
      if (cmd.type === 'thread.set') {
        // Above auto needs an approving session (12 T1).
        if (cmd.permMode === 'full' && !hub.sessions) {
          ws.send(JSON.stringify({ type: 'ack', clientId: cmd.clientId, ok: false, code: 'forbidden', error: 'full access needs an enrolled device with an active session' }))
          return
        }
        ws.send(JSON.stringify({ type: 'ack', clientId: cmd.clientId, ok: true }))
        const { type, clientId, threadId, ...fields } = cmd
        event(threadId, 'thread', fields)
        const t = hub.threads.find((x) => x.id === threadId)
        if (t) shellThread(t)
        return
      }
      if (cmd.clientId) ws.send(JSON.stringify({ type: 'ack', clientId: cmd.clientId, ok: true }))
    })
  })
  return hub
}

/** A place (appNav.js) on a phone: in its bar (Home, Chats, Conductor), else in the Menu's drawer. */
export async function phonePlace(page, name) {
  const inBar = page.locator(`.ph-tabbar .ph-tab[aria-label="${name}"]`)
  if (await inBar.count()) return inBar.click()
  await page.locator('.ph-tabbar .ph-tab[data-tab="menu"]').click()
  await page.getByRole('navigation', { name: 'Menu' }).getByRole('button', { name, exact: true }).click()
}

/** A control in Settings (Machines: 'settings', 'accounts', 'team', 'themes'), phone or desktop. */
export async function openSetting(page, id) {
  if (await page.locator('#side .ph').count()) {
    await phonePlace(page, 'Settings')
    await page.locator(`.ph-setting[data-menu="${id}"]`).click()
  } else {
    await deskPlace(page, 'Settings')
    await page.locator(`.app-setting[data-menu="${id}"]`).click()
  }
}

/** A place on a desktop's sidebar. */
export async function deskPlace(page, name) {
  await page.locator('#rail').getByRole('button', { name, exact: true }).click()
}
