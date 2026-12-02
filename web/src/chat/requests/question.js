// The state of answering one question request: which question is shown,
// what is picked for each, and typed answers ("Type your own answer").
// Pure; the cards and the composer share one per request (requests/ui.js).

/** @typedef {{header?: string, question: string, options?: {label: string, description?: string}[], multiSelect?: boolean}} Spec */

/** @param {Spec[]} questions */
export function initQuestion(questions) {
  return { questions: Array.isArray(questions) ? questions : [], step: 0, picks: {}, typed: {} }
}

const current = (s) => s.questions[s.step]

/** Picks option `i` (0-based) of the current question. Single choice replaces; multi toggles. */
export function pick(s, i) {
  const q = current(s)
  const opt = q?.options?.[i]
  if (!opt) return s
  const key = q.question
  const prev = s.picks[key] ?? []
  const next = q.multiSelect ? (prev.includes(opt.label) ? prev.filter((x) => x !== opt.label) : [...prev, opt.label]) : [opt.label]
  const typed = { ...s.typed }
  delete typed[key]
  return { ...s, picks: { ...s.picks, [key]: next }, typed }
}

/** A typed answer for the current question replaces its picks. */
export function type(s, text) {
  const q = current(s)
  if (!q || !text.trim()) return s
  const picks = { ...s.picks }
  delete picks[q.question]
  return { ...s, typed: { ...s.typed, [q.question]: text.trim() }, picks }
}

/** The current question's answer text, or '' when nothing is chosen. Multi-select joins with ", " (02 2.2). */
export function answerFor(s, q = current(s)) {
  if (!q) return ''
  if (s.typed[q.question]) return s.typed[q.question]
  return (s.picks[q.question] ?? []).join(', ')
}

export const isLast = (s) => s.step >= s.questions.length - 1
export const canAdvance = (s) => answerFor(s) !== ''

/** Moves to the next question; returns the same state on the last one. */
export function next(s) {
  return isLast(s) ? s : { ...s, step: s.step + 1 }
}

export function back(s) {
  return s.step > 0 ? { ...s, step: s.step - 1 } : s
}

/** Every question answered: the answers map request.respond takes, else null. */
export function answers(s) {
  const out = {}
  for (const q of s.questions) {
    const a = answerFor(s, q)
    if (!a) return null
    out[q.question] = a
  }
  return out
}
