import { createPortal } from 'preact/compat'
import { useLayoutEffect, useRef, useState } from 'preact/hooks'
import { VideoClip } from './VideoClip.jsx'

// Snapshot only this timeline's mounted openers, in reading order. Retained
// chats and reply previews stay out. Incoming rows can't shift an open slide.
const media = new WeakMap()
export function useGallery(file, ImageSlide) {
  const [gallery, setGallery] = useState(null)
  const trigger = {
    'data-gallery-item': '',
    ref: (node) => { if (node) media.set(node, file) },
    onClick(e) {
      const button = e.currentTarget
      const root = button.closest('.chat-scroll')
      const buttons = root ? [...root.querySelectorAll('[data-gallery-item]')] : [button]
      const slides = buttons.map((node) => ({
        file: media.get(node),
        caption: node.closest('.chat-media')?.querySelector('figcaption')?.textContent || '',
        video: node.closest('.chat-gallery-clip')?.querySelector('video'),
      }))
      setGallery({ slides, initial: buttons.indexOf(button) })
    },
  }
  return [trigger, gallery && createPortal(
    <Gallery {...gallery} ImageSlide={ImageSlide} close={() => setGallery(null)} />, document.body,
  )]
}

function Gallery({ slides, initial, ImageSlide, close }) {
  const [index, setIndex] = useState(initial)
  const dialog = useRef(null)
  const start = useRef(null)
  const { file, caption, video } = slides[index]
  const count = slides.length
  const step = (delta) => {
    start.current = null
    dialog.current.querySelector('.chat-viewer-close').focus({ preventScroll: true })
    setIndex((i) => Math.max(0, Math.min(count - 1, i + delta)))
  }
  useLayoutEffect(() => {
    const modal = dialog.current
    const previous = document.activeElement
    modal.showModal()
    // Stop duplicate sound. Silent previews resume when the gallery closes.
    const clips = slides.map((s) => s.video).filter(Boolean)
    for (const v of clips) {
      v.dataset.covered = 'true'
      v.dispatchEvent(new Event('gallerychange'))
      if (!v.paused) v.pause()
    }
    return () => {
      modal.close()
      if (previous?.isConnected) previous.focus({ preventScroll: true })
      for (const v of clips) {
        delete v.dataset.covered
        if (v.isConnected) v.dispatchEvent(new Event('gallerychange'))
      }
    }
  }, [slides])
  function key(e) {
    if (e.target.tagName === 'VIDEO' || e.altKey || e.metaKey || e.ctrlKey) return
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
    e.preventDefault()
    e.stopPropagation()
    step(e.key === 'ArrowLeft' ? -1 : 1)
  }
  function down(e) {
    start.current = null
    if (!e.isPrimary || e.button !== 0 || e.target.closest('button, [data-zoomed="true"], .chat-gallery-caption')) return
    if (e.target.tagName === 'VIDEO' && e.clientY > e.target.getBoundingClientRect().bottom - 56) return
    start.current = { id: e.pointerId, x: e.clientX, y: e.clientY }
  }
  function up(e) {
    const p = start.current
    start.current = null
    if (!p || p.id !== e.pointerId) return
    const dx = e.clientX - p.x
    if (Math.abs(dx) > Math.max(48, 1.5 * Math.abs(e.clientY - p.y))) step(dx < 0 ? 1 : -1)
  }
  return (
    <dialog ref={dialog} class="chat-viewer" aria-label={file.name || (video ? 'Video' : 'Image')}
      onCancel={(e) => { e.preventDefault(); close() }} onKeyDown={key}
      onPointerDownCapture={down} onPointerUpCapture={up} onPointerCancel={() => { start.current = null }}>
      <button type="button" class="chat-viewer-close" aria-label="Close" onClick={close}>×</button>
      {video ? (
        <VideoClip key={index} src={video.src.split('#')[0]} size={file.size} label={caption || file.name || 'Video'} />
      ) : <ImageSlide key={index} image={file} />}
      {count > 1 && (
        <div class="chat-gallery-nav">
          <button type="button" aria-label="Previous media" disabled={!index} onClick={() => step(-1)}>‹</button>
          <span aria-live="polite">{index + 1} / {count}</span>
          <button type="button" aria-label="Next media" disabled={index === count - 1} onClick={() => step(1)}>›</button>
        </div>
      )}
      {caption && <div class="chat-gallery-caption">{caption}</div>}
    </dialog>
  )
}
