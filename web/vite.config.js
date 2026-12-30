import { readFileSync } from 'node:fs'
import { defineConfig } from 'vite'
import tailwindcss from '@tailwindcss/vite'

// The wake word (src/chat/conductor/wakeword.js) runs openWakeWord's models
// through onnxruntime-web, loaded on demand from /wakeword/ort/ when wake
// mode is turned on (never part of the main bundle). Its package exposes no
// path to these files, so the build copies them out of node_modules.
const ORT_FILES = ['ort.wasm.min.mjs', 'ort-wasm-simd-threaded.mjs', 'ort-wasm-simd-threaded.wasm']
const ortRuntime = () => ({
  name: 'papaya-ort-runtime',
  apply: 'build',
  generateBundle() {
    for (const f of ORT_FILES) {
      this.emitFile({ type: 'asset', fileName: `wakeword/ort/${f}`, source: readFileSync(`node_modules/onnxruntime-web/dist/${f}`) })
    }
  },
})

// Stamp the chat bundle's static JS and CSS dependencies onto <script src="/boot.js">
// so boot.js can preload them in <head> when papaya.chat.mode === 'on', overlapping
// chat code download/parse with index.js, /api/capabilities, and /ws/chat without
// fetching a single byte of chat code on terminal-only hubs.
const chatPreload = () => ({
  name: 'papaya-chat-preload',
  apply: 'build',
  transformIndexHtml: {
    order: 'post',
    handler(html, ctx) {
      const bundle = ctx.bundle
      if (!bundle) return html
      const liveChunk = Object.values(bundle).find(
        (item) =>
          item.type === 'chunk' &&
          ((typeof item.facadeModuleId === 'string' && item.facadeModuleId.endsWith('/src/chat/live.js')) ||
            (Array.isArray(item.moduleIds) && item.moduleIds.some((id) => id.endsWith('/src/chat/live.js')))),
      )
      if (!liveChunk) return html
      const entryFiles = new Set(
        Object.values(bundle)
          .filter((item) => item.type === 'chunk' && item.isEntry)
          .map((item) => item.fileName),
      )
      const js = new Set()
      const css = new Set()
      const seen = new Set()
      const walk = (fileName) => {
        if (seen.has(fileName) || entryFiles.has(fileName)) return
        seen.add(fileName)
        const item = bundle[fileName]
        if (!item || item.type !== 'chunk') return
        js.add('/' + item.fileName)
        for (const c of item.viteMetadata?.importedCss ?? []) css.add('/' + c)
        for (const imp of item.imports ?? []) walk(imp)
      }
      walk(liveChunk.fileName)
      const attrs = []
      if (js.size) attrs.push(`data-chat-js="${[...js].join(',')}"`)
      if (css.size) attrs.push(`data-chat-css="${[...css].join(',')}"`)
      // The phone landing page is a dynamic import. Only add its extra
      // dependencies, leaving the shared graph in the chat lists above.
      const phone = Object.values(bundle).find((item) =>
        item.type === 'chunk' && item.facadeModuleId?.endsWith('/src/chat/sidebar/PhoneHome.jsx'))
      if (phone) {
        const sharedCSS = new Set(css)
        js.clear()
        walk(phone.fileName)
        const styles = [...css].filter((file) => !sharedCSS.has(file))
        if (js.size) attrs.push(`data-phone-js="${[...js].join(',')}"`)
        if (styles.length) attrs.push(`data-phone-css="${styles.join(',')}"`)
      }
      if (!attrs.length) return html
      return html.replace('<script src="/boot.js"></script>', `<script src="/boot.js" ${attrs.join(' ')}></script>`)
    },
  },
})

// The chat's fixture mode (?chat-fixture=…, src/chat/devFixture.js) exists
// only in a test build (`npm run build:test`, mode chat-test) and in the dev
// server. In a production build the flag is false, the branch in main.js is
// removed, and no fixture or mock code is emitted (scripts/check-dist.mjs).
export default defineConfig(({ mode }) => ({
  define: {
    __PAPAYA_CHAT_FIXTURES__: JSON.stringify(mode === 'chat-test' || mode === 'development'),
  },
  plugins: [tailwindcss(), ortRuntime(), chatPreload()],
  // The chat views (src/chat/**/*.jsx) are Preact components. esbuild compiles
  // their JSX to calls into preact/jsx-runtime; no plugin and no eval needed.
  esbuild: {
    jsx: 'automatic',
    jsxImportSource: 'preact',
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    // Everything is inlined or bundled: this app is served on a tailnet with no
    // guaranteed route to the internet, so a runtime fetch to any CDN would hang.
    assetsInlineLimit: 4096,
  },
  server: {
    proxy: {
      '/api': 'http://localhost:8080',
      '/upload': 'http://localhost:8080',
      '/ws': { target: 'ws://localhost:8080', ws: true },
    },
  },
}))
