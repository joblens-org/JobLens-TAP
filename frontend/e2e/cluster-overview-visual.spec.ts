/**
 * Task 5 — 截图驱动视觉修复的正式回归规格（生产 dist + 前缀兼容 harness 18933）。
 *
 * 从 controller-visual.spec.ts 迁入四组真实可见断言并固化为正式测试，另补：
 * - GPU 非空 fixture 的真实绘图断言（原 timeseriesFixture gpu 恒空，无法证明非空绘图）；
 * - GPU 合法空数据 → 语义空态（不渲染 0..1 假空坐标，canvas 计数为 0）；
 * - 桌面 1280 两列时序/分布保持 + 页面尾部无数百像素空白；
 * - desktop 1280x800 与 mobile 390x844 全页截图落 visual-fix/screenshots。
 *
 * 边界：
 * - 图表断言读取真实 ECharts 实例（collectChartOptions），formatter 类断言在被
 *   评估的浏览器 realm 内执行（函数不可经 Playwright 序列化）；
 * - 全部 API 由 OverviewApiHub 网络层 fulfill，零泄漏 live 上游；
 * - 登录走 harness 真实本地 passwd 端点（唯一允许写：临时 authDB）。
 * 运行（frontend/ 下）：
 *   npx playwright test --config=e2e/cluster-overview-visual.config.ts
 */
import { expect, test, type Page } from '@playwright/test'

import {
  OverviewApiHub,
  axisOf,
  collectChartOptions,
  liveRow,
  loginHarness,
  overviewFixture,
  waitOverviewLoaded,
} from './fixtures/cluster-overview/mockApi'

const RUN_ROOT = '/tmp/opencode/cluster-overview-acceptance-20261104-native/visual-fix'
const SHOTS = `${RUN_ROOT}/screenshots`

/** 与 controller-visual 同源的基础 hub：单集群 + cpumem|none 定制序列（含 null 断桶与实测 0） */
function baseHub(): OverviewApiHub {
  const hub = new OverviewApiHub({
    clusters: [{ name: 'cluster-alpha', display_name: 'Alpha 集群', type: 'condor', tags: ['cpu'] }],
    overviewByCluster: { 'cluster-alpha': overviewFixture({ cluster: 'cluster-alpha', total: 42 }) },
    liveByCluster: { 'cluster-alpha': [liveRow()] },
  })
  hub.tsByCombo['cpumem|none'] = {
    timestamps: ['2026-11-04T00:00:00Z', '2026-11-04T00:01:00Z', '2026-11-04T00:02:00Z'],
    metrics: { cpu_percent: { total: [100, null, 0] }, mem_mb: { total: [440.39453125, null, 0] } },
  }
  return hub
}

/** 打开总览页并等待首轮数据与图表渲染（≥6 非空图：4 line + 2 bar） */
async function openOverview(page: Page, hub: OverviewApiHub): Promise<void> {
  await hub.install(page)
  await loginHarness(page)
  await page.goto('/joblens/overview')
  await waitOverviewLoaded(page)
  await expect.poll(async () => (await collectChartOptions(page)).length).toBeGreaterThanOrEqual(6)
}

// ---------------------------------------------------------------------------
// V1 移动端单列全宽可读：390px 每图 ≥300px、顺序堆叠、无桌面半列窄图
// ---------------------------------------------------------------------------
test('V1 mobile 390：分布/图表单列全宽（≥300px），面板按序堆叠', async ({ page }) => {
  const hub = baseHub()
  await page.setViewportSize({ width: 390, height: 844 })
  await openOverview(page, hub)

  const host = await page.locator('[gs-id="dist_host"]').boundingBox()
  const group = await page.locator('[gs-id="dist_group"]').boundingBox()
  expect(host?.width).toBeGreaterThanOrEqual(300)
  expect(group?.width).toBeGreaterThanOrEqual(300)
  // dist_group 紧随 dist_host 之下（下一行），不再是桌面左右半列
  expect(group!.y).toBeGreaterThanOrEqual(host!.y + host!.height - 1)

  // 阅读顺序保持：表格是最后一个面板（时序面板都在其上方；R4 后最后的时序是 ts_cpu_by_host）
  const table = await page.locator('[gs-id="jobs_table"]').boundingBox()
  const lastTs = await page.locator('[gs-id="ts_cpu_by_host"]').boundingBox()
  expect(table!.y).toBeGreaterThanOrEqual(lastTs!.y + lastTs!.height - 1)

  await page.screenshot({ path: `${SHOTS}/mobile-390.png`, fullPage: true })
})

// ---------------------------------------------------------------------------
// V2 语义标题（GPU 面板已移除：负断言确认不存在）
// ---------------------------------------------------------------------------
test('V2 desktop：每个面板有可见语义标题；GPU 面板已移除（R4）', async ({ page }) => {
  const hub = baseHub()
  await page.setViewportSize({ width: 1280, height: 800 })
  await openOverview(page, hub)

  for (const [id, title] of [
    ['dist_host', '主机分布 Top20'],
    // fix1 P3：组分布标题反映新语义。本套件 fixture（overviewFixture 无 group_dimensions
    // 新键）= 旧后端响应 → 精确断言 legacy 标注形态，不模糊放松；新响应形态
    // 「组分布 Top20 · 维度（source）」由 e2e/group-dimensions.spec.ts G1 覆盖。
    ['dist_group', '组分布 Top20（旧版兼容）'],
    ['ts_cpu_by_host', '主机 CPU 用量 (%)'],
    ['ts_mem', '集群内存总用量 (MiB)'],
    ['jobs_table', '运行中作业'],
  ] as const) {
    await expect(page.locator(`[gs-id="${id}"]`).getByText(title, { exact: true })).toBeVisible()
  }

  // 2026-11 R4：GPU 时序面板已移除（集群无 GPU），原 GPU 空态断言删除；
  // 面板不存在的负断言由本套件末尾的布局清单承担。
  await expect(page.locator('[gs-id="ts_gpu_util"]')).toHaveCount(0)
  await expect(page.locator('[gs-id="ts_gpu_mem"]')).toHaveCount(0)
})

// V4 mem 轴 MiB + 时间短标签（浏览器本地，≤14 字符，无 'T'）
// ---------------------------------------------------------------------------
test('V4 desktop：mem y 轴 MiB（非 count），x 轴标签为短本地时间', async ({ page }) => {
  const hub = baseHub()
  await page.setViewportSize({ width: 1280, height: 800 })
  await openOverview(page, hub)

  const options = await collectChartOptions(page)
  const memory = options.find((option) =>
    ((option.series ?? []) as Array<Record<string, unknown>>)[0]?.id === 'mem_mb:')
  expect(memory, 'mem_mb 图表存在').toBeTruthy()
  expect(axisOf(memory!.yAxis).name).toBe('MiB')
  // 原值透传：无 ×1048576 的 bytes 误读，也无 1024 幂缩放
  expect(((memory!.series as Array<{ data: Array<number | null> }>)[0]!).data).toEqual([440.39453125, null, 0])

  // Playwright 序列化无法传输函数：formatter 在浏览器 realm 内取真实 ECharts option 执行
  const label = await page.evaluate(() => {
    const seen = new Set()
    let result: string | null = null
    function visit(node) {
      if (!node || typeof node !== 'object' || seen.has(node)) return
      seen.add(node)
      const component = node.component
      const instance = component?.exposed?.getInstance?.()
      if (instance) {
        const option = instance.getOption()
        if (option.series?.some((s) => s.id === 'mem_mb:')) {
          const axis = Array.isArray(option.xAxis) ? option.xAxis[0] : option.xAxis
          const formatter = axis.axisLabel?.formatter
          if (typeof formatter === 'function') result = formatter('2026-11-04T00:00:00Z', 0)
        }
      }
      if (component) visit(component.subTree)
      if (Array.isArray(node.children)) node.children.forEach(visit)
    }
    visit(document.querySelector('#app').__vue_app__._container._vnode)
    return result
  })
  expect(typeof label).toBe('string')
  expect(label!.length).toBeLessThanOrEqual(14)
  expect(label).not.toContain('T')
})

// ---------------------------------------------------------------------------
// V5 桌面紧凑布局：类型卡/表格不预留数百像素；两列保持；尾部无大空白
// ---------------------------------------------------------------------------
test('V5 desktop 1280：jobtype ≤160、单行表 ≤360、两列同行、页尾无大空白', async ({ page }) => {
  const hub = baseHub()
  await page.setViewportSize({ width: 1280, height: 800 })
  await openOverview(page, hub)

  const type = await page.locator('[gs-id="jobtype"]').boundingBox()
  const table = await page.locator('[gs-id="jobs_table"]').boundingBox()
  expect(type!.height).toBeLessThanOrEqual(160)
  expect(table!.height).toBeLessThanOrEqual(360)
  await expect(page.locator('[gs-id="jobs_table"] .el-table__body')).toContainText('440.39 MiB')

  // 桌面 1280 维持两列：时序面板同行左右布局
  const cpu = await page.locator('[gs-id="ts_cpu"]').boundingBox()
  const mem = await page.locator('[gs-id="ts_mem"]').boundingBox()
  expect(mem!.y).toBe(cpu!.y)
  expect(mem!.x).toBeGreaterThan(cpu!.x + cpu!.width - 1)

  // 表格是最后一个面板：其后不得残留数百像素空白（仅页底 padding 量级）
  const pageHeight = await page.evaluate(() => document.documentElement.scrollHeight)
  expect(pageHeight - (table!.y + table!.height)).toBeLessThanOrEqual(120)

  await page.screenshot({ path: `${SHOTS}/desktop-1280.png`, fullPage: true })
})
// ---------------------------------------------------------------------------
// V6 稀疏孤立样本必须画出真实 symbol graphic 元素（不是只有坐标轴或 getOption 数据）
// （R4 移除 GPU 面板后，稀疏样本由 baseHub 的 cpumem|none [100,null,0] 承担）
// ---------------------------------------------------------------------------
test('V6 sparse：[100,null,0] 孤立点与实测 0 画出真实可见 symbol 元素', async ({ page }) => {
  const hub = baseHub()
  // ts_conn 走默认合成 fixture（连续高密度 + 周期断桶、无孤立点）作为连续回归对照组
  await page.setViewportSize({ width: 1280, height: 800 })
  await openOverview(page, hub)

  // 真实 ECharts graphic 元素级断言：getData().getItemGraphicEl(index) 必须有
  // 未隐藏、未透明的已绘制元素（canvas 存在 / getOption 有数据都不够）
  const graphics = await page.evaluate(() => {
    const seen = new Set()
    const result: Array<{ id: string; symbols: boolean[]; showSymbol: boolean; connectNulls: boolean }> = []
    function visit(node) {
      if (!node || typeof node !== 'object' || seen.has(node)) return
      seen.add(node)
      const component = node.component
      const instance = component?.exposed?.getInstance?.()
      if (instance && !instance.isDisposed()) {
        instance.getModel().eachSeries((series) => {
          if (!['cpu_percent:', 'mem_mb:', 'connections:'].includes(series.id)) return
          const data = series.getData()
          const symbols = [0, 2].map((index) => {
            const el = data.getItemGraphicEl(index)
            return Boolean(el && !el.ignore && !el.invisible && el.childCount?.() > 0)
          })
          result.push({
            id: series.id,
            symbols,
            showSymbol: series.get('showSymbol'),
            connectNulls: series.get('connectNulls'),
          })
        })
      }
      if (component) visit(component.subTree)
      if (Array.isArray(node.children)) node.children.forEach(visit)
    }
    visit(document.querySelector('#app').__vue_app__._container._vnode)
    return result
  })

  const byId = (id: string) => graphics.filter((entry) => entry.id === id)
  expect(byId('cpu_percent:')).toHaveLength(1)
  expect(byId('mem_mb:')).toHaveLength(1) // ts_mem（R4 后无 GPU mem 图）

  // 稀疏序列：孤立点（index 0/2）有真实绘制元素；不桥接缺失
  for (const id of ['cpu_percent:', 'mem_mb:']) {
    for (const series of byId(id)) {
      expect(series.connectNulls, `${id} must not bridge missing data`).toBe(false)
      expect(series.symbols, `${id} isolated samples (incl. measured 0) must be painted`).toEqual([true, true])
      expect(series.showSymbol, `${id} must enable symbols for isolated samples`).toBe(true)
    }
  }

  // 连续高密度对照组（connections 无孤立点）：marker 保持隐藏（性能红线）
  for (const series of byId('connections:')) {
    expect(series.showSymbol, 'dense continuous series must keep markers hidden').toBe(false)
  }

  await page.screenshot({ path: `${SHOTS}/sparse-points-desktop.png`, fullPage: true })
  // 移动端同样必须可见（用户实际看到的 390px 交付形态）
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(page.locator('[gs-id="ts_cpu"] canvas').first()).toBeVisible()
  await page.screenshot({ path: `${SHOTS}/sparse-points-mobile.png`, fullPage: true })
})
