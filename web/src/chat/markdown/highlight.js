// highlight.js, loaded lazily: the core on first use, each language on first
// use (04 4.4). Its output is an HTML string; it is turned into elements here
// by DOMParser, keeping only text and <span class="hljs-…">, so nothing from
// it can become markup (highlight.js escapes its input; this is the second
// layer).

import { h } from 'preact'

const LANGS = {
  bash: () => import('highlight.js/lib/languages/bash'),
  c: () => import('highlight.js/lib/languages/c'),
  cpp: () => import('highlight.js/lib/languages/cpp'),
  css: () => import('highlight.js/lib/languages/css'),
  diff: () => import('highlight.js/lib/languages/diff'),
  dockerfile: () => import('highlight.js/lib/languages/dockerfile'),
  go: () => import('highlight.js/lib/languages/go'),
  ini: () => import('highlight.js/lib/languages/ini'),
  java: () => import('highlight.js/lib/languages/java'),
  javascript: () => import('highlight.js/lib/languages/javascript'),
  json: () => import('highlight.js/lib/languages/json'),
  markdown: () => import('highlight.js/lib/languages/markdown'),
  php: () => import('highlight.js/lib/languages/php'),
  python: () => import('highlight.js/lib/languages/python'),
  rust: () => import('highlight.js/lib/languages/rust'),
  sql: () => import('highlight.js/lib/languages/sql'),
  typescript: () => import('highlight.js/lib/languages/typescript'),
  xml: () => import('highlight.js/lib/languages/xml'),
  yaml: () => import('highlight.js/lib/languages/yaml'),
}

const ALIASES = {
  sh: 'bash', shell: 'bash', zsh: 'bash', console: 'bash',
  'c++': 'cpp', cc: 'cpp', hpp: 'cpp', h: 'c',
  docker: 'dockerfile',
  golang: 'go',
  toml: 'ini', conf: 'ini',
  js: 'javascript', jsx: 'javascript', mjs: 'javascript', cjs: 'javascript',
  ts: 'typescript', tsx: 'typescript',
  md: 'markdown',
  py: 'python',
  rs: 'rust',
  html: 'xml', svg: 'xml', vue: 'xml',
  yml: 'yaml',
  patch: 'diff',
}

/** The highlight.js language for a fence's language word, or null. */
export function languageFor(word) {
  const w = String(word ?? '').toLowerCase()
  const name = ALIASES[w] ?? w
  return LANGS[name] ? name : null
}

let core = null
const loading = new Map()

/**
 * Loads the core and one language. Resolves with the engine, or null when the
 * language is unknown or could not load (the block stays plain text).
 */
export function loadLanguage(name) {
  if (!name || !LANGS[name]) return Promise.resolve(null)
  if (!loading.has(name)) {
    loading.set(
      name,
      (async () => {
        core ??= (await import('highlight.js/lib/core')).default
        if (!core.getLanguage(name)) core.registerLanguage(name, (await LANGS[name]()).default)
        return core
      })().catch(() => null),
    )
  }
  return loading.get(name)
}

/** The engine if this language is already loaded (no waiting), else null. */
export function loadedEngine(name) {
  return core && name && core.getLanguage(name) ? core : null
}

const HLJS_CLASS = /^hljs-[\w-]+$/

function toNodes(node) {
  const out = []
  for (const child of node.childNodes) {
    if (child.nodeType === 3) out.push(child.nodeValue)
    else if (child.nodeType === 1) {
      const classes = (child.getAttribute('class') ?? '').split(/\s+/).filter((c) => HLJS_CLASS.test(c))
      const kids = toNodes(child)
      if (child.tagName === 'SPAN' && classes.length) out.push(h('span', { class: classes.join(' ') }, ...kids))
      else out.push(...kids)
    }
  }
  return out
}

/**
 * Highlights code into elements (text and hljs spans only).
 * @returns {Array|null} null when it cannot (the caller shows plain text)
 */
export function highlightToNodes(engine, name, code) {
  if (!engine || typeof DOMParser === 'undefined') return null
  try {
    const html = engine.highlight(code, { language: name, ignoreIllegals: true }).value
    const doc = new DOMParser().parseFromString(`<pre>${html}</pre>`, 'text/html')
    return toNodes(doc.body.firstChild ?? doc.body)
  } catch {
    return null
  }
}
