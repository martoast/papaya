// Markdown in the chat (04 4.4). The text is split into blocks
// (split.js); each block is its own memoized component keyed by index, so
// while a message streams only its last block parses and renders again.
// A block that arrives while streaming fades in once (600 ms, 14.2); the
// fade never replays when the row is re-created.

import { Component } from 'preact'
import { useMemo } from 'preact/hooks'
import { splitMarkdownBlocks } from './split.js'
import { endsInOpenFence, parse, render } from './render.js'
import { CodeBlock } from './code.jsx'
import { createFadeMemory } from './fadeMemory.js'

/** Counts block renders, for the streaming test (U3 acceptance). */
export const markdownStats = { blockRenders: 0 }

// Blocks already shown, by message id and index: a re-created row does not fade again.
const shown = createFadeMemory()

class Block extends Component {
  constructor(props) {
    super(props)
    const key = props.seenKey
    const first = key !== null && shown.firstTime(key)
    this.fresh = props.streaming && first
  }

  shouldComponentUpdate(p) {
    return p.text !== this.props.text || p.openFence !== this.props.openFence || p.breaks !== this.props.breaks
  }

  render({ text, breaks, openFence, skipCache }) {
    markdownStats.blockRenders++
    return (
      <div class={this.fresh ? 'chat-block chat-block-new' : 'chat-block'}>
        {render(parse(text, breaks, { cache: !skipCache }), { CodeBlock, openFence, breaks })}
      </div>
    )
  }
}

/**
 * @param {{text: string, breaks?: boolean, streaming?: boolean, id?: string}} props
 *   id: the item id, so a block's fade is remembered across re-creation
 */
export function Markdown({ text, breaks = false, streaming = false, id = null }) {
  const blocks = useMemo(() => splitMarkdownBlocks(text), [text])
  const last = blocks.length - 1
  return (
    <div class="chat-md" data-streaming={streaming ? 'true' : undefined}>
      {blocks.map((b, i) => (
        <Block
          key={i}
          text={b}
          breaks={breaks}
          streaming={streaming}
          skipCache={streaming && i === last}
          openFence={streaming && i === last && endsInOpenFence(b)}
          seenKey={id ? `${id}:${i}` : null}
        />
      ))}
    </div>
  )
}
