// A fenced code block (04 4.4): title from the info string, lazy
// highlighting, copy (a check on the button for one second), wrap toggle, and
// diff colouring. While the fence is still open the code is highlighted line by
// line, so finished lines keep their DOM nodes and a selection survives.

import { Component } from 'preact'
import { useEffect, useState } from 'preact/hooks'
import { highlightToNodes, languageFor, loadedEngine, loadLanguage } from './highlight.js'

/**
 * Reads a fence's info string: "js title=app.js", "ts src/a.ts", "diff".
 * @returns {{word: string, lang: string|null, title: string}}
 */
export function parseInfo(info) {
  const parts = String(info ?? '').trim().split(/\s+/).filter(Boolean)
  const word = parts[0] ?? ''
  let title = ''
  for (const p of parts.slice(1)) {
    const m = p.match(/^title=(?:"([^"]*)"|'([^']*)'|(.+))$/)
    if (m) title = m[1] ?? m[2] ?? m[3]
    else if (!title && /[./]/.test(p) && /^[\w./@+-]+$/.test(p)) title = p
  }
  return { word, lang: languageFor(word), title }
}

function useEngine(lang) {
  const [engine, setEngine] = useState(() => loadedEngine(lang))
  useEffect(() => {
    if (!lang || engine) return
    let live = true
    loadLanguage(lang).then((e) => live && e && setEngine(e))
    return () => {
      live = false
    }
  }, [lang])
  return engine
}

const diffClass = (line) =>
  line.startsWith('+') ? 'chat-diff-add' : line.startsWith('-') ? 'chat-diff-del' : line.startsWith('@@') ? 'chat-diff-hunk' : undefined

// One line of an open fence; unchanged lines keep their nodes.
class Line extends Component {
  shouldComponentUpdate(p) {
    return p.text !== this.props.text || p.engine !== this.props.engine
  }
  render({ text, engine, lang }) {
    const nodes = engine ? highlightToNodes(engine, lang, text) : null
    return (
      <span class="chat-code-line">
        {nodes ?? text}
        {'\n'}
      </span>
    )
  }
}

function CopyButton({ text }) {
  const [done, setDone] = useState(false)
  useEffect(() => {
    if (!done) return
    const t = setTimeout(() => setDone(false), 1000)
    return () => clearTimeout(t)
  }, [done])
  const copy = () => {
    navigator.clipboard?.writeText(text).then(
      () => setDone(true),
      () => {},
    )
  }
  return (
    <button type="button" class="chat-code-btn" onClick={copy} aria-label={done ? 'Copied' : 'Copy code'}>
      {done ? '✓ Copied' : 'Copy'}
    </button>
  )
}

export function CodeBlock({ code, info, open = false }) {
  const { word, lang, title } = parseInfo(info)
  const [wrap, setWrap] = useState(false)
  const engine = useEngine(lang)
  const text = code.endsWith('\n') ? code.slice(0, -1) : code
  let body
  if (lang === 'diff') {
    body = text.split('\n').map((line, i) => (
      <span key={i} class={diffClass(line)}>
        {line}
        {'\n'}
      </span>
    ))
  } else if (open) {
    body = text.split('\n').map((line, i) => <Line key={i} text={line} engine={engine} lang={lang} />)
  } else {
    body = (engine && highlightToNodes(engine, lang, text)) ?? text
  }
  return (
    <figure class="chat-code">
      <figcaption class="chat-code-head">
        <span class="chat-code-title">{title || word || 'text'}</span>
        <span class="chat-code-actions">
          <button type="button" class="chat-code-btn" aria-pressed={wrap ? 'true' : 'false'} onClick={() => setWrap(!wrap)}>
            Wrap
          </button>
          <CopyButton text={text} />
        </span>
      </figcaption>
      <pre class={wrap ? 'chat-code-pre chat-code-wrap' : 'chat-code-pre'}>
        <code class={lang ? `hljs language-${lang}` : 'hljs'}>{body}</code>
      </pre>
    </figure>
  )
}
