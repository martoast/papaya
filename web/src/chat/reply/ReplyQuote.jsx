// The quoted message: above the composer while replying, and inside the
// message sent (reply.js).

import './reply.css'
import { quoteWords } from './reply.js'

const KIND = {
  image: <path d="M2.5 3.5h11v9h-11zM2.5 10.5l3-3 2.5 2.5 2-2 3.5 3.5M10.5 6.2h0" />,
  video: <path d="M2 4h8.5v8H2zM10.5 7l3.5-2v6l-3.5-2z" />,
  audio: <path d="M8 2.5v7M5.5 5v2a2.5 2.5 0 0 0 5 0V5M8 11.5v2" />,
  file: <path d="M4 2h5l3 3v9H4zM9 2v3h3" />,
}

/**
 * @param {{quote: object, agent?: string, thumb?: any, onOpen?: (() => void)|null, onClear?: (() => void)|null}} p
 */
export function ReplyQuote({ quote, agent, thumb = null, onOpen = null, onClear = null }) {
  const w = quoteWords(quote, agent)
  const body = (
    <>
      <span class="chat-reply-words">
        <span class="chat-reply-who">{w.who}</span>
        <span class="chat-reply-text">
          {w.kind ? (
            <svg viewBox="0 0 16 16" width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              {KIND[w.kind]}
            </svg>
          ) : null}
          <span>{w.text}</span>
        </span>
      </span>
      {thumb}
    </>
  )
  return (
    <div class="chat-reply" data-from={quote.from}>
      {onOpen ? (
        <button type="button" class="chat-reply-body" aria-label={`Go to the message from ${w.who}: ${w.text}`} onClick={onOpen}>
          {body}
        </button>
      ) : (
        <div class="chat-reply-body">{body}</div>
      )}
      {onClear ? (
        <button type="button" class="chat-reply-clear" aria-label="Stop replying to this message" onPointerDown={(e) => e.preventDefault()} onClick={onClear}>
          ×
        </button>
      ) : null}
    </div>
  )
}
