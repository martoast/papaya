// What the request cards share, one per socket: the responder (answers and
// their outcomes) and each question's progress. The card in the timeline, the
// banner above the composer and the composer itself read the same state, so
// answering in one place shows everywhere.

import { createResponder } from './respond.js'
import { initQuestion, pick, type, next, isLast, answers } from './question.js'

/** How long a single-choice pick stays visible before the next question (04 4.7). */
export const ADVANCE_AFTER_MS = 250

/**
 * @param {{socket: object, store?: object, newClientId?: () => string, timers?: {setTimeout: Function, clearTimeout: Function},
 *   isForeground?: (threadId: string) => boolean, watchForeground?: (fn: Function) => () => void, mayApprove?: () => boolean}} o
 *   store: read at the final send boundary, so nothing is answered for a
 *   request no longer pending or a thread that was closed.
 *   isForeground: only the chat in front answers (Sol, 54fc9b6 blocking 3);
 *   watchForeground: a chat leaving the front loses its pending auto-advance
 *   (its pick is kept for its return); mayApprove: the current authority for
 *   an approval or plan (the hello's approval is "here"), read at the send.
 */
export function createRequestsUi({ socket, store = null, newClientId, timers = globalThis, isForeground = () => true, homeShows = () => false, watchForeground = null, mayApprove = () => true }) {
  const responder = createResponder({ socket, ...(newClientId ? { newClientId } : {}) })
  const questions = new Map() // requestId -> question state
  const advance = new Map() // requestId -> timer
  const threadOf = new Map() // requestId -> threadId, for dropping a closed thread's work

  // The final send boundary: the request must still be pending in a thread
  // that is still open, as the store says now (not as a timer remembered it).
  // And it must come from the chat in front, with the authority it needs now.
  // In front: its chat is, or Home shows this exact request's card.
  const front = (request) => isForeground(request.threadId ?? threadOf.get(request.id)) || homeShows(request.id)
  const live = (request) => {
    const threadId = request.threadId ?? threadOf.get(request.id)
    if (!front(request)) return false
    if (request.kind !== 'question' && !mayApprove()) return false
    if (!store) return true
    const state = threadId ? store.selectThreadState(threadId) : null
    if (!state || state.closed) return false
    return store.selectRequest(threadId, request.id)?.status === 'pending'
  }
  const respond = (request, body, kind) => (live(request) ? responder.respond(request.id, body, kind) : Promise.resolve(false))
  const listeners = new Set()
  const notify = () => {
    for (const fn of [...listeners]) fn()
  }
  responder.subscribe(notify)

  // A chat that leaves the front: its auto-advance stops; the pick stays, and
  // an explicit answer is needed after returning.
  const hide = (threadId) => {
    for (const [id, t] of threadOf) {
      if (t !== threadId || !advance.has(id)) continue
      timers.clearTimeout(advance.get(id))
      advance.delete(id)
    }
  }
  // Any change of what is in front: every pending auto-advance whose card
  // is no longer in front (its chat left, or Home stopped showing it)
  // stops; the pick stays for its return.
  watchForeground?.(() => {
    for (const id of [...advance.keys()]) {
      if (front({ id })) continue
      timers.clearTimeout(advance.get(id))
      advance.delete(id)
    }
  })

  const question = (request) => {
    if (request.threadId) threadOf.set(request.id, request.threadId)
    let s = questions.get(request.id)
    if (!s) {
      s = initQuestion(request.payload?.questions)
      questions.set(request.id, s)
    }
    return s
  }
  const setQuestion = (id, s) => {
    questions.set(id, s)
    notify()
  }
  const submit = (request) => {
    const a = answers(question(request))
    if (a) return respond(request, { answers: a }, 'question')
    return Promise.resolve(false)
  }
  const forward = (request) => {
    const s = question(request)
    if (isLast(s)) return submit(request)
    setQuestion(request.id, next(s))
    return Promise.resolve(true)
  }

  return {
    responder,
    question,

    /** Allow, allow for the session, or deny (with the person's words as feedback). */
    decide(request, decision, feedback = '') {
      const body = { decision, ...(feedback ? { feedback } : {}) }
      return respond(request, body, request.kind === 'question' ? 'question' : 'approval')
    },

    /** Keys 1 to 9 and the option buttons. A single-choice pick moves on after a short pause. */
    pick(request, index) {
      const s = pick(question(request), index)
      setQuestion(request.id, s)
      const q = s.questions[s.step]
      if (q && !q.multiSelect && s.picks[q.question]?.length) {
        timers.clearTimeout(advance.get(request.id))
        advance.set(
          request.id,
          timers.setTimeout(() => {
            advance.delete(request.id)
            // Hidden meanwhile: no advance, no answer (the pick waits for its return).
            if (!front(request)) return
            forward(request)
          }, ADVANCE_AFTER_MS),
        )
      }
    },

    /** The composer's text as the current question's answer; then on, or sent. */
    typeAnswer(request, text) {
      setQuestion(request.id, type(question(request), text))
      return forward(request)
    },

    /** Next for a multi-select question (or submit on the last). */
    confirm: (request) => forward(request),

    /** The chat left the front: its pending auto-advance stops (the pick is kept). */
    hide,

    back(request) {
      const s = question(request)
      if (s.step > 0) setQuestion(request.id, { ...s, step: s.step - 1 })
    },

    /** A closed thread (forbidden, not found): every timer and state of its requests goes. */
    dropThread(threadId) {
      for (const [id, t] of [...threadOf]) {
        if (t !== threadId) continue
        timers.clearTimeout(advance.get(id))
        advance.delete(id)
        questions.delete(id)
        responder.settle(id)
        threadOf.delete(id)
      }
      notify()
    },

    /** The request left pending: its local state goes. */
    settle(requestId) {
      timers.clearTimeout(advance.get(requestId))
      advance.delete(requestId)
      questions.delete(requestId)
      responder.settle(requestId)
    },

    subscribe(fn) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
  }
}
