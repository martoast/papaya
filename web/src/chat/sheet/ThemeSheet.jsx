// The phone's theme picker (the owner: "no way to change themes on mobile in
// the chats and terminals"): one bottom sheet, opened from Settings ›
// Appearance, the chat's settings sheet and the terminal page. Each theme is a
// row with a swatch of its colours and its name; the current one is checked;
// a tap applies it at once (the owner's theme, which chats, the list and every
// terminal without its own follow); drag down or Done closes it.

import './themeSheet.css'
import { h, render } from 'preact'
import { useEffect, useState } from 'preact/hooks'
import { Sheet } from './Sheet.jsx'
import { useOwnerTheme } from '../../themes.js'

const pretty = (n) => String(n || '').replace(/[-_]+/g, ' ').replace(/\b\w/g, (c) => c.toUpperCase())
const getJSON = (url) => fetch(url, { credentials: 'same-origin' }).then((r) => (r.ok ? r.json() : Promise.reject(new Error(String(r.status)))))

function Swatch({ colors = {} }) {
  const bg = colors['surface-0'] || colors['term-bg'] || '#0b0c10'
  const fg = colors['text-hi'] || '#f2f2f7'
  const accent = colors.accent || '#ff9447'
  return (
    <span class="theme-swatch" style={{ background: bg }} aria-hidden="true">
      <span class="theme-swatch-line" style={{ background: fg }} />
      <span class="theme-swatch-dot" style={{ background: accent }} />
    </span>
  )
}

export function ThemeSheet({ onClose }) {
  const [themes, setThemes] = useState(null)
  const [active, setActive] = useState('')
  const [error, setError] = useState('')
  useEffect(() => {
    let live = true
    getJSON('/api/themes')
      .then(async (list) => {
        const details = await Promise.all((list.themes || []).map((t) => getJSON(`/api/themes/${encodeURIComponent(t.name)}`).then((d) => ({ ...t, colors: d.colors || {} })).catch(() => ({ ...t, colors: {} }))))
        if (!live) return
        setThemes([{ name: 'default', title: 'Papaya', colors: {} }, ...details.filter((t) => t.name !== 'default')])
        setActive(list.active || 'default')
      })
      .catch((e) => live && setError(`Could not load the themes: ${e.message}`))
    return () => {
      live = false
    }
  }, [])
  const pick = async (name) => {
    if (name === active) return
    const before = active
    setActive(name)
    setError('')
    try {
      await useOwnerTheme(name)
    } catch (e) {
      setActive(before)
      setError(`Could not change it: ${e.message}`)
    }
  }
  return (
    <Sheet open onClose={onClose} title="Appearance" detent={0.65} action={{ label: 'Done', onSelect: onClose }}>
      {error ? <p class="theme-error" role="alert">{error}</p> : null}
      {!themes && !error ? <p class="theme-loading">Loading…</p> : null}
      {themes ? (
        <ul class="theme-list" role="radiogroup" aria-label="Theme">
          {themes.map((t) => (
            <li key={t.name}>
              <button type="button" role="radio" aria-checked={t.name === active ? 'true' : 'false'} class="theme-row" data-theme={t.name} onClick={() => pick(t.name)}>
                <Swatch colors={t.colors} />
                <span class="theme-name">
                  {t.title || pretty(t.name)}
                  {t.hasScene ? <span class="theme-kind">Living scene</span> : t.hasImage ? <span class="theme-kind">Wallpaper</span> : null}
                </span>
                {t.name === active ? (
                  <span class="theme-check" aria-hidden="true">
                    ✓
                  </span>
                ) : null}
              </button>
            </li>
          ))}
        </ul>
      ) : null}
    </Sheet>
  )
}

let host = null
/** Opens the theme sheet (one at a time). */
export function openThemeSheet() {
  if (host) return
  host = document.createElement('div')
  host.className = 'theme-sheet-host'
  document.body.append(host)
  const close = () => {
    if (!host) return
    render(null, host)
    host.remove()
    host = null
  }
  render(h(ThemeSheet, { onClose: close }), host)
}
