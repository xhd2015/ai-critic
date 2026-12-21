import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import { fileURLToPath, URL } from 'node:url'

// https://vite.dev/config/
export default defineConfig({
  plugins: [react()],
  resolve: {
    dedupe: ['react', 'react-dom'],
    alias: {
      '@xhd2015/dot-pkgs-react-cmd': fileURLToPath(new URL('./node_modules/@xhd2015/dot-pkgs-react-cmd/react/cmd/src/index.ts', import.meta.url)),
      '@xhd2015/dot-pkgs-react-terminal': fileURLToPath(new URL('./node_modules/@xhd2015/dot-pkgs-react-terminal/react/terminal/src/index.ts', import.meta.url)),
    },
  },
  server: {
    // Allow any host so port-forwarded domains (e.g. *.xhd2015.xyz) work
    allowedHosts: true,
    // Fail immediately if port 5173 is already in use (don't auto-retry)
    strictPort: true
  },
})
