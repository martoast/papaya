// A failure's reason in words, from whatever the agent or a tool handed back
// (the owner saw a raw JSON blob in the timeline): Claude Code's
// <tool_use_error> wrapper, a JSON body ({"error": {"message"}},
// {"message"}, {"error": "..."}, {"detail"}, {"errors": [{"message"}]}),
// "API Error: 400 {...}", or plain text. One line, short; the raw text stays
// folded under the row for whoever wants it. Pure, tested in Node.

const MAX = 160

function fromJson(obj, depth = 0) {
  if (obj == null || depth > 3) return ''
  if (typeof obj === 'string') return obj
  if (Array.isArray(obj)) return obj.length ? fromJson(obj[0], depth + 1) : ''
  if (typeof obj !== 'object') return String(obj)
  for (const k of ['message', 'error_description', 'detail', 'error', 'errors', 'reason', 'msg', 'description', 'text']) {
    if (obj[k] !== undefined) {
      const v = fromJson(obj[k], depth + 1)
      if (v) return v
    }
  }
  return ''
}

/** The first JSON object or array in text, parsed; null when there is none. */
function jsonIn(text) {
  const at = text.search(/[{[]/)
  if (at < 0) return null
  try {
    return JSON.parse(text.slice(at))
  } catch {
    return null
  }
}

/**
 * The reason for a failure, one short line ('' when there is nothing usable).
 * @param {unknown} raw  the tool's output or error, or the error's message
 */
export function errorWords(raw) {
  let text = typeof raw === 'string' ? raw : raw == null ? '' : fromJson(raw)
  text = text.replace(/<\/?tool_use_error>/g, '').trim()
  if (!text) return ''
  // "API Error: 400 {json}" or a JSON body: its message.
  const parsed = jsonIn(text)
  if (parsed) {
    const msg = fromJson(parsed)
    const before = text.slice(0, text.search(/[{[]/)).replace(/[:\s]+$/, '').trim()
    if (msg) text = before && !/^error$/i.test(before) && !/^api error:?\s*\d*$/i.test(before) ? `${before}: ${msg}` : msg
    else text = before // JSON with nothing in words: no raw JSON on the line
  }
  text = text
    .replace(/^(error|exception)\s*:\s*/i, '')
    .split('\n')
    .map((l) => l.trim())
    .find(Boolean) ?? ''
  text = text.replace(/\s+/g, ' ')
  if (text.length > MAX) text = `${text.slice(0, MAX - 1).trimEnd()}…`
  // Sentence case for the line.
  return text ? text[0].toUpperCase() + text.slice(1) : ''
}
