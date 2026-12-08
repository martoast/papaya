// Markdown -> Preact elements, with no HTML string anywhere (04 4.4, as
// amended with the owner's reviewer: Papaya renders markdown-it's tokens
// straight to elements).
//
// - markdown-it runs with html: false, so HTML in the text is text.
// - The token map below is the allow list: a token type it does not name is
//   rendered as its own text content (it never vanishes, and it never becomes
//   markup).
// - Links: http, https and mailto only, external ones in a new tab with
//   rel="noopener noreferrer". Anything else shows its text.
// - Images: the content security policy (img-src 'self' data: blob:) blocks
//   remote images, and a remote image is a tracking channel anyway, so an
//   image is shown as a link to its address.
// - Inline code that looks like a file path (optionally :line, :line:col,
//   :line-line or #L10-L20) becomes a chip that asks the page to open it.
// - Fenced code is handed to the CodeBlock component (code.jsx).

import MarkdownIt from 'markdown-it'
import { h } from 'preact'

const engines = new Map()

/** The parser; `breaks` keeps single line breaks (user messages). */
export function parser(breaks = false) {
  let md = engines.get(breaks)
  if (!md) {
    md = new MarkdownIt({ html: false, linkify: true, typographer: false, breaks })
    engines.set(breaks, md)
  }
  return md
}

// Parsed tokens by text, bounded, so switching threads does not re-parse.
const CACHE_LIMIT_CHARS = 2_000_000
const cache = new Map()
let cachedChars = 0

/** Tokens for one block, from a bounded cache keyed by its text (bypassed when cache=false, e.g. actively streaming). */
export function parse(text, breaks = false, { cache: useCache = true } = {}) {
  if (!useCache) return parser(breaks).parse(text, {})
  const key = (breaks ? 'b:' : 'p:') + text
  const hit = cache.get(key)
  if (hit) {
    cache.delete(key)
    cache.set(key, hit)
    return hit
  }
  const tokens = parser(breaks).parse(text, {})
  cache.set(key, tokens)
  cachedChars += key.length
  for (const [k] of cache) {
    if (cachedChars <= CACHE_LIMIT_CHARS) break
    cache.delete(k)
    cachedChars -= k.length
  }
  return tokens
}

const SAFE_SCHEME = /^(https?:|mailto:)/i

/** Whether a link target may be followed. */
export function safeHref(href) {
  return typeof href === 'string' && SAFE_SCHEME.test(href.trim())
}

const PATH = /^(?:~?\/|\.{1,2}\/)?(?:[\w.@+-]+\/)*[\w@+-][\w.@+-]*\.[A-Za-z0-9]{1,10}(?::\d+(?:-\d+)?(?::\d+)?|#L\d+(?:-L?\d+)?)?$/
const DIR_PATH = /^(?:~?\/|\.{1,2}\/)(?:[\w.@+-]+\/)*[\w.@+-]+\/?$/

/**
 * Reads a file reference out of inline code: "src/a.js:12", "/etc/hosts",
 * "web/x.ts#L10-L20". Returns null for anything else.
 * @returns {{path: string, line: number|null, endLine: number|null}|null}
 */
export function filePath(text) {
  const t = String(text).trim()
  if (t.length > 300 || /\s/.test(t)) return null
  if (!PATH.test(t) && !DIR_PATH.test(t)) return null
  // A bare word with a dot (a version, a domain) needs a slash to count.
  if (!t.includes('/') && !/:\d|#L\d/.test(t)) return null
  if (/^[a-z]+:\/\//i.test(t)) return null
  let m = t.match(/^(.*?)#L(\d+)(?:-L?(\d+))?$/)
  if (m) return { path: m[1], line: Number(m[2]), endLine: m[3] ? Number(m[3]) : null }
  m = t.match(/^(.*?):(\d+)(?:-(\d+))?(?::\d+)?$/)
  if (m) return { path: m[1], line: Number(m[2]), endLine: m[3] ? Number(m[3]) : null }
  return { path: t, line: null, endLine: null }
}

const openFile = (ref) => () => document.dispatchEvent(new CustomEvent('papaya:open-file', { detail: ref }))

// Block tokens that open and close an element.
const BLOCK = {
  paragraph_open: 'p',
  bullet_list_open: 'ul',
  ordered_list_open: 'ol',
  list_item_open: 'li',
  blockquote_open: 'blockquote',
  thead_open: 'thead',
  tbody_open: 'tbody',
  tr_open: 'tr',
  th_open: 'th',
  td_open: 'td',
  strong_open: 'strong',
  em_open: 'em',
  s_open: 's',
}
const ALIGN = { 'text-align:left': 'left', 'text-align:center': 'center', 'text-align:right': 'right' }

/**
 * @param {object} code   CodeBlock component, given {code, info, open}
 * @param {object} [o]
 * @param {boolean} [o.openFence]  the last fence of the text has not closed yet
 * @param {boolean} [o.breaks]     single line breaks become <br> (user messages)
 */
export function render(tokens, { CodeBlock, openFence = false, breaks = false } = {}) {
  const root = []
  const stack = [{ children: root }]
  const top = () => stack[stack.length - 1]
  const push = (node) => top().children.push(node)
  const open = (tag, props = {}) => stack.push({ tag, props, children: [] })
  const close = () => {
    const el = stack.length > 1 ? stack.pop() : null
    if (el) push(h(el.tag, el.props, ...el.children))
  }
  const atItemStart = () => {
    const cur = top()
    if (cur.children.length) return false
    if (cur.tag === 'li') return true
    return cur.tag === 'p' && stack[stack.length - 2]?.tag === 'li'
  }
  const lastFence = (() => {
    for (let i = tokens.length - 1; i >= 0; i--) if (tokens[i].type === 'fence') return tokens[i]
    return null
  })()

  const inline = (children) => {
    for (let i = 0; i < children.length; i++) {
      const t = children[i]
      switch (t.type) {
        case 'text':
          // A task list item: "[ ] " or "[x] " at the start of an item.
          if (i === 0 && atItemStart() && /^\[[ xX]\] /.test(t.content)) {
            const done = t.content[1] !== ' '
            push(h('input', { type: 'checkbox', checked: done, disabled: true, class: 'chat-task', 'aria-label': done ? 'done' : 'not done' }))
            push(t.content.slice(4))
          } else push(t.content)
          break
        case 'softbreak':
          push(breaks ? h('br', null) : '\n')
          break
        case 'hardbreak':
          push(h('br', null))
          break
        case 'code_inline': {
          const ref = filePath(t.content)
          push(
            ref
              ? h('button', { type: 'button', class: 'chat-path', title: `Open ${t.content}`, onClick: openFile(ref) }, h('code', null, t.content))
              : h('code', null, t.content),
          )
          break
        }
        case 'link_open': {
          const href = t.attrGet('href')
          if (safeHref(href)) {
            const external = /^https?:/i.test(href)
            open('a', external ? { href, target: '_blank', rel: 'noopener noreferrer' } : { href })
          } else open('span', { class: 'chat-link-off', title: 'Link not followed' })
          break
        }
        case 'link_close':
          close()
          break
        case 'image': {
          const src = t.attrGet('src')
          const alt = t.content || 'image'
          push(
            safeHref(src) && /^https?:/i.test(src)
              ? h('a', { href: src, target: '_blank', rel: 'noopener noreferrer', class: 'chat-image-link', title: src }, `Image: ${alt}`)
              : `Image: ${alt}`,
          )
          break
        }
        default:
          if (BLOCK[t.type]) open(BLOCK[t.type])
          else if (/_close$/.test(t.type) && BLOCK[t.type.replace(/_close$/, '_open')]) close()
          // Not in the map: its text, never markup.
          else if (t.content) push(t.content)
      }
    }
  }

  for (const t of tokens) {
    switch (t.type) {
      case 'heading_open': {
        // Headings stay small: h1-h2 look like 1.25 rem, the rest smaller (14.5).
        const level = Math.min(6, Number(t.tag.slice(1)) || 3)
        open(`h${Math.min(6, level + 2)}`, { class: `chat-h${level}` })
        break
      }
      case 'ordered_list_open': {
        const start = Number(t.attrGet('start'))
        open('ol', Number.isFinite(start) && start !== 1 ? { start } : {})
        break
      }
      case 'table_open':
        stack.push({ tag: 'div', props: { class: 'chat-table-wrap' }, children: [] })
        open('table')
        break
      case 'table_close':
        close()
        close()
        break
      case 'th_open':
      case 'td_open': {
        const align = ALIGN[t.attrGet('style')]
        open(t.type === 'th_open' ? 'th' : 'td', align ? { 'data-align': align } : {})
        break
      }
      case 'hr':
        push(h('hr', null))
        break
      case 'paragraph_open':
        // A tight list's paragraphs are hidden: their text sits in the item.
        if (!t.hidden) open('p')
        break
      case 'paragraph_close':
        if (!t.hidden) close()
        break
      case 'inline':
        inline(t.children ?? [])
        break
      case 'fence':
      case 'code_block':
        push(h(CodeBlock, { code: t.content, info: t.type === 'fence' ? t.info : '', open: openFence && t === lastFence }))
        break
      default:
        if (BLOCK[t.type]) open(BLOCK[t.type])
        else if (/_close$/.test(t.type) && (BLOCK[t.type.replace(/_close$/, '_open')] || t.type === 'heading_close')) close()
        else if (t.content) push(h('p', { class: 'chat-md-raw' }, t.content))
    }
  }
  while (stack.length > 1) close()
  return root
}

/** Whether the text ends inside an unclosed code fence. */
export function endsInOpenFence(text) {
  let fence = null
  for (const line of String(text).split('\n')) {
    const m = line.match(/^ {0,3}(`{3,}|~{3,})/)
    if (!m) continue
    if (!fence) fence = m[1]
    else if (m[1][0] === fence[0] && m[1].length >= fence.length && line.trim() === m[1]) fence = null
  }
  return fence !== null
}
