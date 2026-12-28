import { defineConfig, devices } from '@playwright/test'

const port = 4180

export default defineConfig({
  testDir: 'e2e',
  fullyParallel: true,
  retries: 0,
  reporter: 'list',
  use: {
    baseURL: `http://localhost:${port}`,
    timezoneId: 'Europe/Moscow',
    // PW_CHANNEL=chrome берёт установленный браузер вместо скачанного.
    ...(process.env.PW_CHANNEL ? { channel: process.env.PW_CHANNEL } : {}),
  },
  projects: [
    { name: 'desktop', use: { viewport: { width: 1440, height: 900 }, colorScheme: 'dark' } },
    { name: 'phone', use: { ...devices['Pixel 7'], viewport: { width: 390, height: 844 }, colorScheme: 'light' } },
  ],
  webServer: { command: `npm run build:mock && npx vite preview --outDir dist-mock --port ${port}`, port, reuseExistingServer: false },
})
