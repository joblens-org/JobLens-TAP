/**
 * Task 4 验收专用 Playwright 配置 — A 新功能（生产 dist）+ C INK live（只读）。
 *
 * 生产构建 + 前缀兼容 harness（控制器持有：live_harness.py，https://127.0.0.1:18933，
 * 后端 18932 = 临时 DB + 本地 passwd 认证 + INK-only 管理快照 + 真实 RESTD/ES 只读）。
 * 本配置不起 webServer：harness 由控制器管理，规格内只探活不启停。
 * - ignoreHTTPSErrors：harness 自签 localhost 证书（secure __Host- cookie 仍生效）；
 * - 单 worker、chromium project、report/outputDir 落 run 目录；
 * - A 套件在页面网络层 mock 全部 API（fixture 不触达 live 上游）；
 *   C live 套件不加 API mock，只在浏览器层拒绝写请求（见 live 规格）。
 * 运行（frontend/ 下）：
 *   npx playwright test --config=e2e/cluster-overview-acceptance.dist.config.ts
 */
import { defineConfig, devices } from '@playwright/test'

const runRoot = '/tmp/opencode/cluster-overview-acceptance-20261104-native/task-4'

export default defineConfig({
  testDir: '.',
  testMatch: [
    'cluster-overview-features.spec.ts',
    'cluster-overview-live-ink.spec.ts',
  ],
  timeout: 150_000,
  expect: { timeout: 20_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [
    ['list'],
    ['json', { outputFile: `${runRoot}/reports/dist-report.json` }],
    ['junit', { outputFile: `${runRoot}/reports/dist-junit.xml` }],
  ],
  outputDir: `${runRoot}/artifacts/dist`,
  use: {
    baseURL: 'https://127.0.0.1:18933',
    ignoreHTTPSErrors: true,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    actionTimeout: 15_000,
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
})
