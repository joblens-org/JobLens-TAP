import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { effectScope } from 'vue'

import {
  fetchClusterOverview,
  fetchClusterTimeseries,
  fetchRunningJobsLive,
} from '@/api/joblens'
import { getClusters } from '@/api/jobs'
import type { ClusterInfo, ClusterOverview, ClusterTimeseries, JobLiveRow } from '@/api/types'

import { normalizeClusters, useOverviewPage } from '../useOverviewPage'
import { ref } from 'vue'

// node env、无 @vue/test-utils、无 vite vue 插件：.vue 组件无法被加载（Task 8 已核实的
// 全仓测试约束）。页面测试分两层：
// 1. 逻辑层——页面 setup 逻辑抽入 useOverviewPage 纯 composable 直接测试；
// 2. 源级断言——以文本读取 index.vue / router / AppHeader 源码，钉住无法 import 的装配点。
vi.mock('@/api/joblens', () => ({
  fetchClusterOverview: vi.fn(),
  fetchRunningJobsLive: vi.fn(),
  fetchClusterTimeseries: vi.fn(),
}))

vi.mock('@/api/jobs', () => ({
  getClusters: vi.fn(),
}))

// query_clusters 真实 wire 行（backend/internal/viz/jobs/service.go ClusterInfo 序列化键：
// name/display_name/type/tags，无 cluster_name 键）；展示形状由 normalizeClusters 归一。
const clusterRowsFixture = [
  { name: 'c1', display_name: '集群一', type: 'condor', tags: ['tagA'] },
  { name: 'c2', display_name: 'c2', type: 'slurm', tags: [] },
]
const clusterDisplayFixture: ClusterInfo[] = [
  { cluster_name: 'c1', display_name: '集群一' },
  { cluster_name: 'c2', display_name: 'c2' },
]

const overviewFixture: ClusterOverview = {
  total: 2,
  stats: { total: 2, running: 1, idle: 1, holding: 0, completed: 0, other: 0 },
  by_job_type: [{ name: 'simulation', count: 2 }],
  by_host: [{ name: 'node01', count: 2 }],
  by_group: [{ name: 'juno', count: 2 }],
}

const liveRowsFixture: JobLiveRow[] = [
  {
    job_id: '21601.0', cluster_tag: 'tagA', owner: 'wzycc',
    job_type: 'simulation', group: 'juno', host: 'node01',
    job_start_time: '2026-11-03T09:00:00+08:00',
    cpu_percent: 250, mem_mb: 2, connections: 2, pid: '4320',
    cpu_sample_time: '2026-11-03T09:00:10+08:00', net_sample_time: '2026-11-03T09:00:11+08:00',
  },
]

const emptyTs: ClusterTimeseries = { timestamps: [], metrics: {} }

/** fake timers 下的微任务冲刷：推进 0ms 并 await 排队的 promise 链 */
async function flush(): Promise<void> {
  await vi.advanceTimersByTimeAsync(0)
}

describe('normalizeClusters', () => {
  it('query_clusters 真实行 {name,display_name,type,tags} 转换为展示形状（键 cluster_name）', () => {
    expect(normalizeClusters(clusterRowsFixture as unknown)).toEqual(clusterDisplayFixture)
  })

  it('旧实现 string[] 兼容归一化（joblist fetchClusters 同语义）', () => {
    expect(normalizeClusters(['c1', 'c2'] as unknown)).toEqual([
      { cluster_name: 'c1', display_name: 'c1' },
      { cluster_name: 'c2', display_name: 'c2' },
    ])
  })

  it('按 unknown 逐行真实转换：无有效 name 的行丢弃，不靠强转制造 cluster_name', () => {
    expect(normalizeClusters([
      { display_name: 'no-name' },
      { name: 42 },
      null,
      clusterRowsFixture[0],
    ] as unknown)).toEqual([{ cluster_name: 'c1', display_name: '集群一' }])
  })

  it('display_name 缺失/非字符串回退 name', () => {
    expect(normalizeClusters([{ name: 'c3' }, { name: 'c4', display_name: null }] as unknown)).toEqual([
      { cluster_name: 'c3', display_name: 'c3' },
      { cluster_name: 'c4', display_name: 'c4' },
    ])
  })

  it('非数组响应兜底为空列表', () => {
    expect(normalizeClusters(null as unknown)).toEqual([])
    expect(normalizeClusters({ name: 'c1' } as unknown)).toEqual([])
  })
})

describe('useOverviewPage', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-11-03T12:00:00'))
    vi.mocked(fetchClusterOverview).mockResolvedValue(overviewFixture)
    vi.mocked(fetchRunningJobsLive).mockResolvedValue(liveRowsFixture)
    vi.mocked(fetchClusterTimeseries).mockResolvedValue(emptyTs)
    vi.mocked(getClusters).mockResolvedValue(clusterRowsFixture)
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  it('默认 cluster 加载流程：init 拉列表 → 默认选第一个并回写 URL → 启动轮询', async () => {
    const syncCluster = vi.fn()
    const page = useOverviewPage({ syncCluster }) // loadClusters 缺省走 getClusters
    await page.init()
    await flush()

    expect(page.clusters.value).toEqual(clusterDisplayFixture)
    expect(page.clustersReady.value).toBe(true)
    expect(page.clustersError.value).toBeNull()
    expect(page.clusterName.value).toBe('c1')
    expect(syncCluster).toHaveBeenCalledTimes(1)
    expect(syncCluster).toHaveBeenCalledWith('c1')
    // 轮询已启动：快照与实时作业都带选中的集群名
    expect(fetchClusterOverview).toHaveBeenCalledWith('c1')
    expect(fetchRunningJobsLive).toHaveBeenCalledWith('c1')
    // 默认集群路径恰好一轮首拉：watcher 必须在 started=false 时排空，
    // 不与 start() 的 loadAll 重复（重复即每次冷访问 12 请求而非 6）
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
    expect(fetchRunningJobsLive).toHaveBeenCalledTimes(1)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4) // 六面板共享四请求
    // 面板数据上下文可直接组装（Task 8 panelDispatch 契约四字段齐全）
    expect(page.overview.value).toEqual(overviewFixture)
    expect(page.liveLoaded.value).toBe(true)
    expect(page.liveJobs.value).toEqual(liveRowsFixture)
    // host 参数规划透出（total=2 小集群：不降级）
    expect(page.hostPlan.value).toEqual({
      interval: '60s', topN: 20, degraded: false, unsupported: false, refEstimate: 2,
    })
  })

  it('URL ?cluster= 初始值直接采用：不回写 URL，轮询带该集群', async () => {
    const syncCluster = vi.fn()
    const page = useOverviewPage({ initialCluster: 'c2', syncCluster })
    await page.init()
    await flush()

    expect(page.clusterName.value).toBe('c2')
    expect(syncCluster).not.toHaveBeenCalled() // URL 已有集群，无需回写
    expect(fetchClusterOverview).toHaveBeenCalledWith('c2')
  })

  it('selectCluster：更新集群、回写 URL 并全量重拉（含时序）', async () => {
    const syncCluster = vi.fn()
    const page = useOverviewPage({ initialCluster: 'c1', syncCluster })
    await page.init()
    await flush()
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4) // 六面板共享四请求

    page.selectCluster('c3')
    await flush()

    expect(page.clusterName.value).toBe('c3')
    expect(syncCluster).toHaveBeenLastCalledWith('c3')
    expect(fetchClusterOverview).toHaveBeenLastCalledWith('c3')
    expect(fetchRunningJobsLive).toHaveBeenLastCalledWith('c3')
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8) // cluster 变更重拉时序
  })

  it('route query 回读（task-5）：同页 query 变化数据跟随当前 query，且不回写 URL', async () => {
    const syncCluster = vi.fn()
    const queryCluster = ref('c1')
    const page = useOverviewPage({ initialCluster: 'c1', routeCluster: () => queryCluster.value, syncCluster })
    await page.init()
    await flush()
    const overviewCallsAfterInit = vi.mocked(fetchClusterOverview).mock.calls.length
    expect(overviewCallsAfterInit).toBe(1)

    // 模拟 pushState+popstate / 浏览器前进后退：query 变为 c2
    queryCluster.value = 'c2'
    await flush()
    await flush()

    expect(page.clusterName.value).toBe('c2')
    expect(syncCluster).not.toHaveBeenCalled() // URL 已是事实来源，回读入口不回写
    expect(vi.mocked(fetchClusterOverview)).toHaveBeenLastCalledWith('c2')
    expect(vi.mocked(fetchRunningJobsLive)).toHaveBeenLastCalledWith('c2')
  })

  it('route query 回读一致性守卫（task-5）：selectCluster 回写引发的同值 query 变化不重复拉取（防 replace 自激）', async () => {
    const syncCluster = vi.fn()
    const queryCluster = ref('c1')
    const page = useOverviewPage({ initialCluster: 'c1', routeCluster: () => queryCluster.value, syncCluster })
    await page.init()
    await flush()
    expect(vi.mocked(fetchClusterOverview)).toHaveBeenCalledTimes(1)

    // 下拉选择 c3：回写 URL（单次拉取）；router.replace 落地后 query 变为 c3（同值守卫命中）
    page.selectCluster('c3')
    await flush()
    expect(syncCluster).toHaveBeenCalledWith('c3')
    expect(vi.mocked(fetchClusterOverview)).toHaveBeenCalledTimes(2)
    queryCluster.value = 'c3'
    await flush()
    await flush()
    expect(vi.mocked(fetchClusterOverview)).toHaveBeenCalledTimes(2) // 自激防护：无第二波请求

    // 浏览器后退回 c1：数据跟随 query 回切并真实请求 c1
    queryCluster.value = 'c1'
    await flush()
    await flush()
    expect(page.clusterName.value).toBe('c1')
    expect(syncCluster).toHaveBeenCalledTimes(1) // 回读路径不回写
    expect(vi.mocked(fetchClusterOverview)).toHaveBeenLastCalledWith('c1')
  })

  it('轮询启停接线：init 启动；dispose 永久停（retry 不复活已卸载实例）', async () => {
    const page = useOverviewPage({ initialCluster: 'c1' })
    await page.init()
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)

    page.dispose()
    await vi.advanceTimersByTimeAsync(120_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // dispose 后不再轮询

    // F5：dispose 永久使本次实例后续 continuation 失效——retry 是页面重试入口，
    // 卸载后调用不得复活轮询（与首次失败恢复路径「集群列表失败→retry 拉起」区分）
    await page.retry()
    await flush()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 未复活
  })

  it('集群列表失败：记录 clustersError、无默认选择、不启动轮询；恢复后 retry 拉起', async () => {
    const loadClusters = vi.fn(async () => clusterRowsFixture).mockRejectedValueOnce(new Error('boom'))
    const syncCluster = vi.fn()
    const page = useOverviewPage({ loadClusters, syncCluster })
    await page.init()

    expect(page.clustersError.value).toBe('boom')
    expect(page.clusters.value).toEqual([])
    expect(page.clustersReady.value).toBe(true)
    expect(syncCluster).not.toHaveBeenCalled()
    expect(fetchClusterOverview).not.toHaveBeenCalled() // 无集群不发起数据轮询

    loadClusters.mockResolvedValueOnce(clusterRowsFixture)
    await page.retry()
    await flush()

    expect(page.clustersError.value).toBeNull()
    expect(page.clusterName.value).toBe('c1')
    expect(syncCluster).toHaveBeenCalledWith('c1')
    expect(fetchClusterOverview).toHaveBeenCalledWith('c1')
    // retry 恢复路径同样恰好一轮首拉（默认选择 → start 不与 watcher 重复）
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4)
  })

  it('首拉失败（loading 结束且 liveLoaded=false 且 error）：firstLoadFailed 置位，retry 恢复', async () => {
    vi.mocked(fetchClusterOverview).mockRejectedValueOnce(new Error('net down'))
    vi.mocked(fetchRunningJobsLive).mockRejectedValueOnce(new Error('net down'))
    const page = useOverviewPage({ initialCluster: 'c1' })
    await page.init()
    await flush()

    expect(page.loading.value).toBe(false)
    expect(page.error.value).toContain('net down')
    expect(page.liveLoaded.value).toBe(false)
    expect(page.firstLoadFailed.value).toBe(true) // 页面层整页错误态，不放行 jobs 假空态

    // 重试恢复：数据全部就位，错误态消解
    await page.retry()
    await flush()
    expect(page.firstLoadFailed.value).toBe(false)
    expect(page.overview.value).toEqual(overviewFixture)
    expect(page.liveLoaded.value).toBe(true)
  })

  it('live 成功而 overview 首拉失败：liveLoaded 已置真，不触发整页错误态', async () => {
    vi.mocked(fetchClusterOverview).mockRejectedValue(new Error('net down'))
    const page = useOverviewPage({ initialCluster: 'c1' })
    await page.init()
    await flush()

    expect(page.error.value).toContain('net down')
    expect(page.snapshotError.value).toContain('net down') // F4：独立透出供页面渲染非致命告警
    expect(page.liveLoaded.value).toBe(true) // live 数据真实，jobs 表非假空
    expect(page.firstLoadFailed.value).toBe(false)
    expect(page.liveJobs.value).toEqual(liveRowsFixture)
  })

  it('partial 快照：overviewPartial 透出且不触发整页错误态，恢复完整后解除', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue({ ...overviewFixture, partial: true })
    const page = useOverviewPage({ initialCluster: 'c1' })
    await page.init()
    await flush()
    expect(page.overviewPartial.value).toBe(true)
    expect(page.firstLoadFailed.value).toBe(false) // partial 是告警口径，非整页失败

    vi.mocked(fetchClusterOverview).mockResolvedValue(overviewFixture)
    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(page.overviewPartial.value).toBe(false)
  })

  it('组维度透出（Task2）：selected 可写、groupDimension 跟随响应 default 与用户选择', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue({
      ...overviewFixture,
      scheduler_type: 'slurm',
      default_group_dimension: 'slurm_unix_group',
      group_dimensions: [
        { id: 'slurm_unix_group', label: 'Unix组', source: 'group_name', items: [{ name: 'physics', count: 1 }], total: 1, covered_count: 1, missing_count: 0, other_count: 0 },
        { id: 'slurm_account', label: '计费账户', source: 'account', items: [{ name: 'gpupwa', count: 1 }], total: 1, covered_count: 1, missing_count: 0, other_count: 0 },
      ],
    })
    const page = useOverviewPage({ initialCluster: 'c1' })
    await page.init()
    await flush()
    expect(page.groupDimension.value).toBe('slurm_unix_group') // 后端 default
    page.selectedGroupDimension.value = 'slurm_account'
    expect(page.groupDimension.value).toBe('slurm_account') // 用户选择生效
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 纯 viewstate：不发新请求
  })

  it('成功后的瞬时轮询失败：旧数据保留，不触发整页错误态', async () => {
    const page = useOverviewPage({ initialCluster: 'c1' })
    await page.init()
    await flush()
    expect(page.firstLoadFailed.value).toBe(false)

    vi.mocked(fetchClusterOverview).mockRejectedValueOnce(new Error('boom'))
    vi.mocked(fetchRunningJobsLive).mockRejectedValueOnce(new Error('boom'))
    await vi.advanceTimersByTimeAsync(30_000)
    await flush()

    expect(page.error.value).toContain('boom')
    expect(page.overview.value).toEqual(overviewFixture) // 旧数据保留
    expect(page.firstLoadFailed.value).toBe(false) // liveLoaded=true，仅面板级错误提示
  })

  it('时序组合失败：tsError 透出且非整页错误态；恢复成功后清除', async () => {
    vi.mocked(fetchClusterTimeseries).mockRejectedValue(new Error('es down'))
    const page = useOverviewPage({ initialCluster: 'c1' })
    await page.init()
    await flush()

    expect(page.tsError.value).toBe('时序加载失败（4/4 组合）')
    expect(page.liveLoaded.value).toBe(true)
    expect(page.firstLoadFailed.value).toBe(false) // live 成功：非 fatal，页面层仅渲染警告条

    vi.mocked(fetchClusterTimeseries).mockResolvedValue(emptyTs)
    await page.retry()
    await flush()
    expect(page.tsError.value).toBeNull()
  })

  // ---- F5 init/retry 卸载竞态：等待期间的卸载使后续 continuation 永久失效 ----

  /** node 环境下模拟 document 的 visibilitychange（校验卸载后 0 listener） */
  function stubVisibilityDocument(): { fire: () => void; listenerCount: () => number } {
    const listeners = new Set<() => void>()
    vi.stubGlobal('document', {
      get visibilityState() {
        return 'visible'
      },
      addEventListener: (type: string, fn: () => void) => {
        if (type === 'visibilitychange') listeners.add(fn)
      },
      removeEventListener: (type: string, fn: () => void) => {
        if (type === 'visibilitychange') listeners.delete(fn)
      },
    })
    return {
      fire: () => {
        for (const fn of [...listeners]) fn()
      },
      listenerCount: () => listeners.size,
    }
  }

  it('init 等待列表期间 dispose：resolve 后 0 数据请求、0 URL 回写、0 轮询、0 listener', async () => {
    const doc = stubVisibilityDocument()
    let resolveClusters!: (rows: unknown) => void
    const loadClusters = vi.fn(() => new Promise<unknown>(resolve => { resolveClusters = resolve }))
    const syncCluster = vi.fn()
    const page = useOverviewPage({ loadClusters, syncCluster })

    const initPromise = page.init() // 挂起在 loadClusterList
    page.dispose()
    resolveClusters(clusterRowsFixture)
    await initPromise
    await flush()

    expect(page.clusterName.value).toBe('') // 未默认选择
    expect(syncCluster).not.toHaveBeenCalled() // 未回写 URL
    expect(fetchClusterOverview).not.toHaveBeenCalled() // 0 数据请求
    expect(fetchClusterTimeseries).not.toHaveBeenCalled()
    expect(doc.listenerCount()).toBe(0) // 0 visibility listener（未 start）
    await vi.advanceTimersByTimeAsync(120_000) // 0 定时器
    expect(fetchClusterOverview).not.toHaveBeenCalled()
    expect(syncCluster).not.toHaveBeenCalled()
  })

  it('init 等待期间宿主 effectScope 释放：resolve 后同样 0 请求 0 监听（onScopeDispose 路径）', async () => {
    const doc = stubVisibilityDocument()
    let resolveClusters!: (rows: unknown) => void
    const loadClusters = vi.fn(() => new Promise<unknown>(resolve => { resolveClusters = resolve }))
    const scope = effectScope()
    let page!: ReturnType<typeof useOverviewPage>
    scope.run(() => {
      page = useOverviewPage({ loadClusters })
      void page.init()
    })
    scope.stop() // 组件卸载等价于宿主作用域终止
    resolveClusters(clusterRowsFixture)
    await flush()

    expect(page!.clusterName.value).toBe('')
    expect(fetchClusterOverview).not.toHaveBeenCalled()
    expect(fetchClusterTimeseries).not.toHaveBeenCalled()
    expect(doc.listenerCount()).toBe(0)
    await vi.advanceTimersByTimeAsync(120_000)
    expect(fetchClusterOverview).not.toHaveBeenCalled()
  })

  it('retry 在途卸载：列表 resolve 后不重启轮询；dispose 幂等', async () => {
    const page = useOverviewPage({ initialCluster: 'c1' })
    await page.init()
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
    page.dispose() // 首个实例不再参与本用例（其定时器不干扰断言）

    let resolveClusters!: (rows: unknown) => void
    const loadClusters = vi.fn(() => new Promise<unknown>(resolve => { resolveClusters = resolve }))
    const retryPage = useOverviewPage({ initialCluster: 'c1', loadClusters })
    const firstInit = retryPage.init()
    resolveClusters(clusterRowsFixture) // 首轮 init 的列表
    await firstInit
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2)

    const retryPromise = retryPage.retry() // stop → init（挂起在列表）
    retryPage.dispose()
    retryPage.dispose() // 幂等：重复 dispose 不抛错不翻转
    resolveClusters(clusterRowsFixture) // retry 挂起中的列表
    await retryPromise
    await flush()

    expect(fetchClusterOverview).toHaveBeenCalledTimes(2) // retry continuation 失效，未重启
    await vi.advanceTimersByTimeAsync(120_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2) // 无新增轮询
  })
})

describe('页面装配源级断言', () => {
  /** 以文本读取仓库源文件（.vue 在 node 测试环境无法 import，见文件头说明） */
  function readSource(relative: string): string {
    return readFileSync(fileURLToPath(new URL(relative, import.meta.url)), 'utf8')
  }

  it('index.vue：overview 局部只读 CSS 网格布局 + OverviewPanelHost 分发 + JobStatsCards 装配', () => {
    const source = readSource('../index.vue')
    expect(source).toContain("import OverviewPanelHost from './components/OverviewPanelHost.vue'")
    expect(source).toContain("import JobStatsCards from '@/views/joblens/joblist/components/JobStatsCards.vue'")
    expect(source).toContain('DEFAULT_OVERVIEW_DASHBOARD')
    // task-5：overview 局部只读网格（不再复用全站 GridStack 显示；panelconfig 仍驱动跨度与顺序）
    expect(source).toContain('overview-grid')
    expect(source).toMatch(/data-panel-id="panel\.id"/) // 语义稳定标记：验收定位不依赖布局库
    expect(source).toMatch(/gs-id="panel\.id"/) // controller-visual 选择子兼容
    expect(source).toMatch(/gridColumn: `span \$\{panel\.grid\.w\}`/) // 跨度来自 panel.grid.w
    expect(source).toMatch(/@media \(max-width: 768px\)/) // ≤768 单列全宽（overview 局部断点）
    expect(source).toContain(':data="panelContext"')
    expect(source).toContain(':loading="loading"')
    expect(source).toMatch(/:stats="overview\.stats"/)
  })

  it('index.vue：URL ?cluster= 同步、query 回读、首拉失败兜底与轮询接线', () => {
    const source = readSource('../index.vue')
    expect(source).toContain("import { useOverviewPage } from './useOverviewPage'")
    expect(source).toMatch(/route\.query\.cluster/) // 初始值来自 URL
    expect(source).toMatch(/routeCluster/) // task-5：query 回读源（同页 query 变化数据跟随）
    expect(source).toMatch(/router\.replace\(\{ query: \{ \.\.\.route\.query, cluster \}\s*\}\)/) // 同步出口
    expect(source).toMatch(/firstLoadFailed/) // 整页错误态分支
    expect(source).toMatch(/clustersReady && panels\.length > 0 && clusterName/) // init 前不渲染面板，防 init 前空态闪现
    expect(source).toMatch(/@click="retry"/) // 重试入口
    expect(source).toMatch(/cluster: clusterName\.value/) // 「在作业列表中查看」带集群参数
    expect(source).toMatch(/onMounted\(/)
    expect(source).toMatch(/onUnmounted\(/) // dispose 提前释放接线
  })

  it('index.vue：时序失败警告条（非 fatal 分支内 clustersReady + tsError → warning el-alert）', () => {
    const source = readSource('../index.vue')
    expect(source).toMatch(/v-if="clustersReady && tsError !== null"/) // 列表就绪后呈现，init 前不闪现
    expect(source).toMatch(/:title="tsError"/)
    expect(source).toMatch(/type="warning"/)
    expect(source).toMatch(/:closable="false"/)
    expect(source).toMatch(/show-icon/)
  })

  it('index.vue：host 预算降级/超限以文字告警呈现（文字自明，不靠颜色），规划恢复后消失', () => {
    const source = readSource('../index.vue')
    expect(source).toMatch(/v-if="clustersReady && \(hostPlan\?\.degraded \|\| hostPlan\?\.unsupported\)"/) // 列表就绪后呈现；规划非降级即无告警（恢复）
    expect(source).toMatch(/:title="hostPlanNotice"/)
    expect(source).toMatch(/const hostPlanNotice = computed/) // 文案在页面层组装（含粒度/TopN/规模文字）
    expect(source).toMatch(/hostPlan/) // useOverviewPage → 页面透传
  })

  it('index.vue：partial 持续告警与非致命快照错误告警（错误可见，不静默陈旧）', () => {
    const source = readSource('../index.vue')
    expect(source).toMatch(/v-if="clustersReady && overviewPartial"/) // partial 持续告警直至恢复完整
    expect(source).toMatch(/数据不完整/)
    expect(source).toMatch(/!firstLoadFailed && snapshotError !== null/) // 非 fatal 场景错误可见
    expect(source).toMatch(/:title="snapshotError"/)
    expect(source).toMatch(/snapshotError/) // useOverviewPage → 页面透传
    expect(source).toMatch(/overviewPartial/)
  })

  it('index.vue：组维度 viewstate 与面板 typed emit 接线（Task2）', () => {
    const source = readSource('../index.vue')
    expect(source).toMatch(/@select-dimension="onSelectDimension"/) // 面板维度选择 → 页面 viewstate
    expect(source).toMatch(/@view-jobs="viewInJobList"/) // 面板作业入口 → 页面统一导航（router 在页面层）
    expect(source).toMatch(/groupDimension: groupDimension\.value/) // panelContext 携带生效维度
    expect(source).toMatch(/hasCluster: clusterName\.value !== ''/) // 未选集群禁用入口
    expect(source).toMatch(/selectedGroupDimension\.value = dimension/) // 回写可写 viewstate
  })

  it('router：/joblens 壳内注册 overview 子路由', () => {
    const source = readSource('../../../../router/index.ts')
    expect(source).toMatch(/path: 'overview'/)
    expect(source).toMatch(/name: 'ClusterOverview'/)
    expect(source).toContain('@/views/joblens/overview/index.vue')
  })

  it('AppHeader：导航入口（下拉命令 → /joblens/overview）', () => {
    const source = readSource('../../../../components/AppHeader.vue')
    expect(source).toContain('command="cluster-overview"')
    expect(source).toContain('集群总览')
    expect(source).toMatch(/router\.push\('\/joblens\/overview'\)/)
  })
})
