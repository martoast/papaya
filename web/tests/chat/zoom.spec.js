import { test, expect, chromium } from '@playwright/test'
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

// 200% browser zoom, as the browser does it: the browser's own page zoom set
// through Chrome's tabs API (chrome.tabs.setZoom, the same zoom as Ctrl and +)
// by a small unpacked extension (zoom-extension/), in a persistent Chromium
// context. Not an emulation: Chrome itself reports the zoom factor.
// Writes results and screenshots to EVIDENCE_DIR (default test-results/evidence).

const DIR = process.env.EVIDENCE_DIR || 'test-results/evidence'
const EXT = fileURLToPath(new URL('./zoom-extension', import.meta.url))
const BASE = `http://127.0.0.1:${process.env.PAPAYA_TEST_PORT || 8099}`

test('200% browser zoom: the chat views reflow without sideways scrolling', async () => {
  mkdirSync(DIR, { recursive: true })
  const ctx = await chromium.launchPersistentContext(mkdtempSync(join(tmpdir(), 'papaya-zoom-')), {
    channel: 'chromium',
    headless: true,
    viewport: { width: 1280, height: 800 },
    args: [`--disable-extensions-except=${EXT}`, `--load-extension=${EXT}`],
  })
  try {
    let [sw] = ctx.serviceWorkers()
    if (!sw) sw = await ctx.waitForEvent('serviceworker')
    const page = ctx.pages()[0] ?? (await ctx.newPage())
    const results = []
    for (const name of ['06-long-stream', '08-composer', '10-requests', '11-sidebar']) {
      await page.goto(`${BASE}/?chat-fixture=${name}&chat-realtime=0`)
      await expect.poll(() => page.evaluate(() => document.querySelector('.chat-composer') !== null)).toBe(true)
      await page.waitForTimeout(800)
      const zoom = await sw.evaluate(() => self.setZoomAll(2))
      await page.waitForTimeout(800)
      const m = await page.evaluate(() => {
        const se = document.scrollingElement
        const composer = document.querySelector('.chat-composer')?.getBoundingClientRect()
        const send = document.querySelector('.chat-composer-actions button')?.getBoundingClientRect()
        const sidebar = document.querySelector('.chat-side')?.getBoundingClientRect()
        return {
          cssViewport: `${innerWidth}x${innerHeight}`,
          devicePixelRatio,
          pageScrollsSideways: se.scrollWidth > se.clientWidth,
          composerInView: composer ? composer.top >= 0 && composer.bottom <= innerHeight + 1 : null,
          composerButtonInView: send ? send.right <= innerWidth + 1 && send.bottom <= innerHeight + 1 : null,
          sidebarShown: Boolean(sidebar && sidebar.width > 0),
        }
      })
      await page.screenshot({ path: join(DIR, `browserZoom200-${name}.png`) })
      results.push({ fixture: name, browserZoom: zoom[0], ...m })
      await sw.evaluate(() => self.setZoomAll(1))
    }
    writeFileSync(join(DIR, 'browser-zoom-200.json'), JSON.stringify({ check: '200% browser zoom (chrome.tabs.setZoom 2)', window: '1280x800', input: 'none', motion: 'no-preference', results }, null, 2) + '\n')
    for (const r of results) {
      expect(r.browserZoom).toBe(2)
      expect(r.cssViewport).toBe('640x400')
      expect(r.pageScrollsSideways).toBe(false)
      expect(r.composerInView).toBe(true)
      expect(r.composerButtonInView).toBe(true)
    }
  } finally {
    await ctx.close()
  }
})
