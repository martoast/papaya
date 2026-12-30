// A video the agent shared, seen without pressing play (Alex, 2026-12-23: an
// iPhone shows a paused video as a black box). Its first picture shows at
// once (#t: Safari paints a frame only when asked for a moment of it), and it
// plays by itself, silent and in a loop, while it is on the screen. The
// person's own hand always wins: a pause stays paused, and a clip whose sound
// they turned on is theirs, played once through and not stopped by scrolling.
//
// Only the first picture, with play one tap away, when they ask for less
// motion or less data, for a large file, and where the browser refuses to
// play by itself (an iPhone in Low Power Mode).

import { useEffect, useRef } from 'preact/hooks'

/** The largest file played without being asked: phones are often on LTE. */
export const AUTOPLAY_MAX = 25 * (1 << 20)

/** Whether a clip of size bytes may play by itself here. */
export function mayAutoplay(size, win = globalThis) {
  if (Number(size) > AUTOPLAY_MAX) return false
  if (win.navigator?.connection?.saveData) return false
  return !win.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches
}

/** @param {{src: string, size?: number, label: string}} p */
export function VideoClip({ src, size = 0, label }) {
  const ref = useRef(null)
  useEffect(() => {
    const v = ref.current
    if (!v || !globalThis.IntersectionObserver || !mayAutoplay(size)) return
    let theirs = false // the person took over: nothing here plays or stops it
    let ours = false // the pause under way is this code's
    let shown = false
    const sync = () => {
      if (theirs) return
      if (shown && !document.hidden && !v.dataset.covered) {
        // As a property: browsers let only a muted video play by itself.
        v.muted = true
        v.loop = true
        v.play()?.catch(() => {}) // refused: the first picture stays
      } else if (!v.paused) {
        ours = true
        v.pause()
      }
    }
    const onPause = () => {
      // The browser pauses a page it hides; that is nobody's choice either.
      if (!ours && !document.hidden && shown) theirs = true
      ours = false
    }
    const onVolume = () => {
      if (v.muted) return
      theirs = true
      v.loop = false // with sound it is watched, not glanced at
    }
    const seen = new IntersectionObserver(
      ([e]) => {
        shown = e.isIntersecting && e.intersectionRatio >= 0.5
        sync()
      },
      { threshold: [0, 0.5] },
    )
    seen.observe(v)
    v.addEventListener('pause', onPause)
    v.addEventListener('volumechange', onVolume)
    v.addEventListener('gallerychange', sync)
    document.addEventListener('visibilitychange', sync)
    return () => {
      seen.disconnect()
      v.removeEventListener('pause', onPause)
      v.removeEventListener('volumechange', onVolume)
      v.removeEventListener('gallerychange', sync)
      document.removeEventListener('visibilitychange', sync)
    }
  }, [src, size])
  return <video ref={ref} class="chat-media-video" src={`${src}#t=0.1`} controls playsinline preload="metadata" aria-label={label} />
}
