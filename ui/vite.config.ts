/// <reference types="vitest/config" />
import { writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import { knollMock } from './mock/plugin.ts'

const outDir = fileURLToPath(new URL('../internal/web/dist', import.meta.url))
// Two pages: the app, and the notch panel (a small bundle of its own).
const input = {
  main: fileURLToPath(new URL('./index.html', import.meta.url)),
  notch: fileURLToPath(new URL('./notch.html', import.meta.url)),
}

// The build empties internal/web/dist. Git tracks dist/.keep so that
// `go:embed all:dist` compiles before the first UI build: write it back.
function keepFile(): Plugin {
  return {
    name: 'knoll-keep-file',
    apply: 'build',
    writeBundle() {
      writeFileSync(`${outDir}/.keep`, '')
    },
  }
}

// KNOLL_API=http://127.0.0.1:7777 proxies /api to a real Knoll server.
// Without it, `bun run dev` serves the in-memory mock API from ./mock.
const realApi = process.env.KNOLL_API

export default defineConfig({
  plugins: [react(), keepFile(), ...(realApi ? [] : [knollMock()])],
  build: {
    outDir,
    emptyOutDir: true,
    // noVNC uses top-level await.
    target: 'es2022',
    chunkSizeWarningLimit: 700,
    rollupOptions: { input },
  },
  server: realApi ? { proxy: { '/api': { target: realApi, ws: true, changeOrigin: true } } } : {},
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test/setup.ts'],
    include: ['src/**/*.test.{ts,tsx}', 'mock/**/*.test.ts'],
    // Above the 5 s of asyncUtilTimeout (src/test/setup.ts), so a slow wait fails with its own message.
    testTimeout: 15_000,
    // pointer.test.ts reads notch.css?raw and Nodes.test.tsx reads styles.css?raw (only main.tsx
    // imports styles.css, so the app under test has no styles); other CSS stays empty in tests.
    css: { include: [/notch\.css/, /styles\.css/] },
  },
})
