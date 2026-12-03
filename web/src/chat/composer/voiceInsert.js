// Pure caret insertion helper for voice transcripts in the chat composer.
// Inserts the transcript at [start, end], adding a separating space when
// adjacent to non-whitespace text, and never submits the composer.

/**
 * @param {string} current
 * @param {number} start
 * @param {number} end
 * @param {string} transcript
 * @returns {{ text: string, caret: number }}
 */
export function insertTranscript(current, start, end, transcript) {
  const base = String(current ?? '')
  const spoken = String(transcript ?? '').trim()
  const s = Number.isFinite(start) ? Math.max(0, Math.min(start, base.length)) : base.length
  const e = Number.isFinite(end) ? Math.max(s, Math.min(end, base.length)) : s
  if (!spoken) return { text: base, caret: e }

  const before = base.slice(0, s)
  const after = base.slice(e)
  const needLead = before.length > 0 && !/\s$/.test(before)
  const needTrail = after.length > 0 && !/^\s/.test(after)
  const piece = `${needLead ? ' ' : ''}${spoken}${needTrail ? ' ' : ''}`
  const text = before + piece + after
  const caret = before.length + (needLead ? 1 : 0) + spoken.length
  return { text, caret }
}
