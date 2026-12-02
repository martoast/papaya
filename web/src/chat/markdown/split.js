// Cuts Markdown into blocks at blank lines where no block is open, so a
// streaming message re-parses only its last block (04 4.4, T3's
// splitMarkdownBlocks). Never cut:
// - inside a code fence (``` or ~~~, closed by a fence of the same kind at
//   least as long);
// - inside a list: a blank line followed by an indented line or another list
//   item continues it.
// Gives up (one block) when the text has syntax that depends on the whole
// document: link reference definitions, footnotes, setext headings, raw HTML
// lines.

const FENCE = /^ {0,3}(`{3,}|~{3,})/
const LIST_ITEM = /^ {0,3}([-*+]|\d{1,9}[.)])(\s|$)/
const WHOLE_DOC = [
  /^ {0,3}\[[^\]]+\]:\s*\S/m, // link reference definition
  /\[\^[^\]]+\]/, // footnote
  /^ {0,3}<[a-zA-Z/!?]/m, // raw HTML line
]
const SETEXT = /^ {0,3}(=+|-+)\s*$/
const BLANK = /^\s*$/

function hasSetext(lines) {
  let inFence = null
  for (let i = 1; i < lines.length; i++) {
    const f = lines[i - 1].match(FENCE)
    if (f) inFence = inFence ? (f[1][0] === inFence[0] && f[1].length >= inFence.length ? null : inFence) : f[1]
    if (inFence) continue
    const prev = lines[i - 1]
    // "---" after a paragraph line is a setext heading; after a blank line or
    // a list item it is a rule or an item.
    if (SETEXT.test(lines[i]) && !BLANK.test(prev) && !LIST_ITEM.test(prev) && !/^ {0,3}(#|>|\||`{3}|~{3})/.test(prev)) return true
  }
  return false
}

/**
 * @param {string} text
 * @returns {string[]} blocks; joined with "\n\n"-ish separators they make the text
 */
export function splitMarkdownBlocks(text) {
  if (typeof text !== 'string' || text === '') return []
  if (WHOLE_DOC.some((re) => re.test(text))) return [text]
  const lines = text.split('\n')
  if (hasSetext(lines)) return [text]

  const blocks = []
  let cur = []
  let fence = null // the opening fence marker while inside one
  let inList = false

  const flush = () => {
    // Trailing blank lines belong to no block.
    while (cur.length && BLANK.test(cur[cur.length - 1])) cur.pop()
    if (cur.length) blocks.push(cur.join('\n'))
    cur = []
    inList = false
  }

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    if (fence) {
      cur.push(line)
      const m = line.match(FENCE)
      if (m && m[1][0] === fence[0] && m[1].length >= fence.length && line.trim() === m[1]) fence = null
      continue
    }
    const open = line.match(FENCE)
    if (open) {
      if (!cur.length || BLANK.test(cur[cur.length - 1])) {
        // A fence after a blank line starts its own block.
        if (cur.length && !inList) flush()
      }
      fence = open[1]
      cur.push(line)
      continue
    }
    if (BLANK.test(line)) {
      // Find the next non-blank line to decide whether this blank ends a block.
      let j = i + 1
      while (j < lines.length && BLANK.test(lines[j])) j++
      const next = lines[j]
      const continues = inList && next !== undefined && (/^\s/.test(next) || LIST_ITEM.test(next))
      if (continues) {
        cur.push(line)
        continue
      }
      if (next === undefined) {
        cur.push(line)
        continue
      }
      flush()
      i = j - 1
      continue
    }
    if (!cur.length && LIST_ITEM.test(line)) inList = true
    else if (LIST_ITEM.test(line) && cur.length) inList = inList || LIST_ITEM.test(cur[0])
    cur.push(line)
  }
  flush()
  return blocks
}
