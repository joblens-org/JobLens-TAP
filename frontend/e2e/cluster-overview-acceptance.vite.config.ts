/**
 * Task 4 验收专用 Playwright 配置 — B 固定回归套件（Vite dev 隔离端口）。
 *
 * 与全局 playwright.config.ts 的差异（run-id 专用，不改全局默认行为）：
 * - 端口 13110（独立，不复用 3100/3000/18933）；reuseExistingServer=false 强制新起；
 * - 后端代理指向封闭端口 18999：任何未被规格 mock 的 API 请求会立即失败，
 *   杜绝泄漏到真实上游（固定回归一律本地 mock）；
 * - report/outputDir 全部落验收 run 目录；单 worker、chromium project。
 * 运行（frontend/ 下）：
 *   npx playwright test --config=e2e/cluster-overview-acceptance.vite.config.ts
 */
import { defineConfig, devices } from '@playwright/test'

const port = 13110
const runRoot = '/tmp/opencode/cluster-overview-acceptance-20261104-native/task-4'

export default defineConfig({
  testDir: '.',
  testMatch: [
    'cluster-overview-regression.spec.ts',
    'timezone.spec.ts',
    'service-unavailable.spec.ts',
    'admin-overview.spec.ts',
    'admin-detail-authorization.spec.ts',
    'monitored-history.spec.ts',
    'share-dialog.spec.ts',
  ],
  timeout: 90_000,
  expect: { timeout: 20_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [
    ['list'],
    ['json', { outputFile: `${runRoot}/reports/regression-report.json` }],
    ['junit', { outputFile: `${runRoot}/reports/regression-junit.xml` }],
  ],
  outputDir: `${runRoot}/artifacts/regression`,
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: `npx vite --port ${port} --strictPort --host 127.0.0.1`,
    cwd: '..', // 配置在 e2e/ 下，Vite 需在 frontend/ 根运行（index.html/vite.config 所在地）
    url: `http://127.0.0.1:${port}/joblens/`,
    reuseExistingServer: false,
    timeout: 120_000,
    env: { ...process.env, VITE_BACKEND_PROXY_TARGET: 'http://127.0.0.1:18999' } as Record<string, string>,
  },
})
