// Screen-reader announcements (14.11): two polite live regions used in turn
// (a repeated message is still spoken), spoken only once focus has been still
// for 250 ms, a newer message of the same kind replacing one still waiting,
// and cleared after 7 s. Lines that need the person use role="alert" where
// they are drawn (banners, errors); this is for state changes.

import { systemClock } from './clock.js'

export const STILL_MS = 250
export const CLEAR_MS = 7000

/**
 * @param {{regions: [{textContent: string}, {textContent: string}], clock?: object}} o
 * @returns {{announce: (text: string, kind?: string) => void, focusMoved: () => void, dispose: () => void}}
 */
export function createAnnouncer({ regions, clock = systemClock }) {
  let turn = 0
  let lastFocus = -Infinity
  const waiting = new Map() // kind -> timer
  const clears = []

  const speak = (text) => {
    const region = regions[turn]
    turn = 1 - turn
    regions[turn].textContent = '' // the other one is emptied, so the two never repeat each other
    region.textContent = text
    clears.push(clock.setTimeout(() => {
      if (region.textContent === text) region.textContent = ''
    }, CLEAR_MS))
  }

  const schedule = (kind, text) => {
    clock.clearTimeout(waiting.get(kind))
    const wait = Math.max(0, lastFocus + STILL_MS - clock.now())
    waiting.set(
      kind,
      clock.setTimeout(() => {
        // Focus moved again while waiting: wait for it to be still.
        if (clock.now() - lastFocus < STILL_MS) {
          schedule(kind, text)
          return
        }
        waiting.delete(kind)
        speak(text)
      }, wait),
    )
  }

  return {
    announce(text, kind = 'status') {
      if (text) schedule(kind, text)
    },
    focusMoved() {
      lastFocus = clock.now()
    },
    dispose() {
      for (const t of waiting.values()) clock.clearTimeout(t)
      for (const t of clears) clock.clearTimeout(t)
      waiting.clear()
    },
  }
}
