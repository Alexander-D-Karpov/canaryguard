import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

const target = process.env.API_URL ?? 'http://localhost:8090'

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      '^/(canaryguard\\.v1\\.|files/|docs/)': { target, ws: true, changeOrigin: false },
    },
  },
  // Мелкие шрифты не встраиваем в стили: data: запрещает Content-Security-Policy.
  build: { target: 'es2023', sourcemap: false, assetsInlineLimit: 0 },
  test: { environment: 'happy-dom', include: ['src/**/*.test.ts', 'src/**/*.test.tsx'] },
})
