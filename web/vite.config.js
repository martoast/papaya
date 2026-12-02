import { defineConfig } from 'vite'
import tailwindcss from '@tailwindcss/vite'

// The chat's fixture mode (?chat-fixture=…, src/chat/devFixture.js) exists
// only in a test build (`npm run build:test`, mode chat-test) and in the dev
// server. In a production build the flag is false, the branch in main.js is
// removed, and no fixture or mock code is emitted (scripts/check-dist.mjs).
export default defineConfig(({ mode }) => ({
  define: {
    __PAPAYA_CHAT_FIXTURES__: JSON.stringify(mode === 'chat-test' || mode === 'development'),
  },
  plugins: [tailwindcss()],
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
