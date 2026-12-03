// A chat's own terminal (the owner's ruling), laid out as T3's drawer
// (docs/chat/17-layout.md 17.7): opened from the chat, on the chat's machine
// and account, starting in its folder. The hub resolves all of that from the
// thread (POST /api/sessions {thread}), so a chat's terminal cannot be
// pointed at another machine.
//
// Desktop: a drawer at the bottom of the main column, under the timeline and
// composer: 280 px by default, from 180 px to 75% of the window's height,
// resized by its top edge (6 px; 16 px on touch), its height saved per chat.
// The header's toggle shows or hides it; Close ends its session.
// Phone (< 768 px): the terminal is a full-screen page over the chat, with a
// way back.
//
// The drawer has a header of its own, with room for what an agent does in it
// (typing, Stop) when agents may use it (a design question with Sol).
//
// This module is the layout's numbers and its saved state, framework-free;
// the terminal itself is made by the page (main.js passes the factory), so
// the chat module never imports terminal code.

export const DRAWER_DEFAULT = 280
export const DRAWER_MIN = 180
export const DRAWER_MAX_RATIO = 0.75
/** Below this window width the terminal is a full-screen page. */
export const PAGE_MAX = 767

const KEY = 'papaya.chat.drawer.v1'

/** A drawer height kept within its limits for a window this tall. */
export const clampHeight = (h, windowHeight) => Math.round(Math.max(DRAWER_MIN, Math.min(Number.isFinite(h) ? h : DRAWER_DEFAULT, Math.max(DRAWER_MIN, windowHeight * DRAWER_MAX_RATIO))))

/** The drawer's height for a thread, remembered in this browser. */
export function heightFor(threadId, windowHeight, storage = globalThis.localStorage) {
  try {
    const all = JSON.parse(storage?.getItem(KEY) ?? '{}')
    return clampHeight(typeof all?.[threadId] === 'number' ? all[threadId] : DRAWER_DEFAULT, windowHeight)
  } catch {
    return clampHeight(DRAWER_DEFAULT, windowHeight)
  }
}

/** Remembers the drawer's height for a thread. */
export function rememberHeight(threadId, height, storage = globalThis.localStorage) {
  try {
    const all = JSON.parse(storage?.getItem(KEY) ?? '{}') || {}
    all[threadId] = Math.round(height)
    storage?.setItem(KEY, JSON.stringify(all))
  } catch {
    // Private mode or a full quota: the height is only a convenience.
  }
}

/** 'drawer' or 'page' for a window this wide. */
export const layoutFor = (windowWidth) => (windowWidth > PAGE_MAX ? 'drawer' : 'page')

/** The height a drag of the drawer's top edge to y gives it (the main column's bottom at `bottom`). */
export const heightAt = (y, bottom, windowHeight) => clampHeight(bottom - y, windowHeight)

/**
 * The terminal session request for a chat: the hub resolves the machine, the
 * account and the start folder from the thread.
 */
export const terminalRequest = (threadId, cols = 80, rows = 24) => ({ thread: threadId, cols, rows })
