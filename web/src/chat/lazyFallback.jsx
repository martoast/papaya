// Shared lazy-chunk loader hook and visible recovery notice so a failed or
// stale-rollout dynamic import never leaves navigation, confirmation, or
// sheets blank with no way out.

import { useCallback, useEffect, useState } from 'preact/hooks'

/**
 * Loads a lazy module and picks an export, exposing retryable failure state.
 * @template T
 * @param {() => Promise<any>} load
 * @param {(mod: any) => T} pick
 */
export function useLazyComponent(load, pick) {
  const [state, setState] = useState({ comp: null, failed: false, attempt: 0 })

  useEffect(() => {
    let live = true
    Promise.resolve()
      .then(() => load())
      .then((mod) => {
        if (!live) return
        const comp = pick(mod)
        if (!comp) throw new Error('missing lazy export')
        setState((s) => ({ ...s, comp, failed: false }))
      })
      .catch(() => {
        if (live) setState((s) => ({ ...s, failed: true }))
      })
    return () => {
      live = false
    }
  }, [state.attempt])

  const retry = useCallback(() => {
    setState((s) => ({ comp: null, failed: false, attempt: s.attempt + 1 }))
  }, [])

  return { Component: state.comp, failed: state.failed, retry }
}

/** Visible recovery bar shown when an on-demand view chunk fails to load.
 *  Browsers permanently cache failed static ES module URLs in the document's
 *  module map (and stale-rollout hashes are gone on the server), so Reload is
 *  the reliable recovery path. */
export function LazyErrorNotice({ message, onClose = null, reload = () => globalThis.location?.reload?.() }) {
  return (
    <div class="chat-lazy-error" role="alert">
      <span class="chat-lazy-error-text">{message}</span>
      <span class="chat-lazy-error-actions">
        <button type="button" class="chat-link" onClick={reload}>
          Reload
        </button>
        {onClose ? (
          <button type="button" class="chat-link" onClick={onClose}>
            Close
          </button>
        ) : null}
      </span>
    </div>
  )
}

/** Opens the lazy ThemeSheet chunk, surfacing a visible notice on load failure. */
export function openThemeSheetLazy(notify = null) {
  return import('./sheet/ThemeSheet.jsx')
    .then((m) => m.openThemeSheet())
    .catch(() => {
      if (notify) notify("Couldn't load themes — reload to retry.", 'error')
    })
}
