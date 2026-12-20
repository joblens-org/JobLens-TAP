/**
 * R2 手动验收专用 Playwright 配置（2026-11 R1/R2/R3/R4 · 82.26 手动 Go 单体栈）。
 *
 * 与全局 playwright.config.ts 的差异：
 * - 不起本地 Vite：被测对象是 82.26 上的生产构建 dist + 部署等价 nginx
 *   （:8091，经 ssh -L 隧道映射为本机 R2_MANUAL_BASE，默认 127.0.0.1:18091），
 *   后端为宿主机 :8092 手动 Go 单体（JOBLENS_AUTH_MODE=dev）；
 * - 只拾取 r2-overview-manual.spec.ts，spec 内部按 R2_MANUAL_BASE 门控 skip；
 * - 报告/产物落 /tmp/opencode，不进入常规 CI 输出目录。
 *
 * 运行（frontend/ 下，先建隧道 ssh -N -L 18091:192.168.82.26:8091 jetson）：
 *   R2_MANUAL_BASE=http://127.0.0.1:18091 npx playwright test --config=e2e/r2-overview-manual.config.ts
 */
import { defineConfig, devices } from '@playwright/test'

const base = process.env.R2_MANUAL_BASE || 'http://127.0.0.1:18091'

export default defineConfig({
  // config 位于 e2e/ 下：testDir 相对 config 文件解析，'.' 即本目录
  testDir: '.',
  testMatch: '**/r2-overview-manual.spec.ts',
  timeout: 90_000,
  expect: { timeout: 20_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [['list']],
  use: {
    baseURL: base,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  outputDir: '/tmp/opencode/r2-manual-artifacts',
})
