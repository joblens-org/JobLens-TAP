import { defineConfig, devices } from '@playwright/test'

const backend = process.env.E2E_BACKEND_TARGET || 'http://127.0.0.1:8080'
const port = Number(process.env.E2E_PORT || 3100)

export default defineConfig({
  testDir: './e2e',
  timeout: 90_000,
  expect: { timeout: 20_000 },
  fullyParallel: false,
  workers: 1,
  reporter: [['list'], ['json', { outputFile: process.env.E2E_REPORT || 'e2e-report.json' }]],
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    trace: 'off',
    video: 'off',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: `npx vite --port ${port} --strictPort --host 127.0.0.1`,
    url: `http://127.0.0.1:${port}/joblens/`,
    reuseExistingServer: true,
    timeout: 120_000,
    env: { ...process.env, VITE_BACKEND_PROXY_TARGET: backend } as Record<string, string>,
  },
})
