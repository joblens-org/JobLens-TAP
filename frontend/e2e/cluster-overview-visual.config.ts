/**
 * Task 5 视觉修复专用 Playwright 配置 — 正式视觉规格（生产 dist + harness 18933）。
 *
 * 与 cluster-overview-acceptance.dist.config.ts 同源（同 harness，不冲突启停）：
 * - harness 由控制器持有（live_harness.py：https://127.0.0.1:18933），本配置不起 webServer；
 * - dist 由 harness 直接服务 frontend/dist，构建后新指纹自动生效；
 * - 产物隔离在 visual-fix/ 目录，不覆盖 task-4 与 controller-visual 阶段的失败日志/截图。
 * 运行（frontend/ 下）：
 *   npx playwright test --config=e2e/cluster-overview-visual.config.ts
 */
import { defineConfig, devices } from '@playwright/test'

const runRoot = '/tmp/opencode/cluster-overview-acceptance-20261104-native/visual-fix'

export default defineConfig({
  testDir: '.',
  testMatch: ['cluster-overview-visual.spec.ts'],
  timeout: 90_000,
  expect: { timeout: 20_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [
    ['list'],
    ['json', { outputFile: `${runRoot}/visual-fix-report.json` }],
  ],
  outputDir: `${runRoot}/artifacts/visual-fix`,
  use: {
    baseURL: 'https://127.0.0.1:18933',
    ignoreHTTPSErrors: true,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    actionTimeout: 15_000,
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
})
