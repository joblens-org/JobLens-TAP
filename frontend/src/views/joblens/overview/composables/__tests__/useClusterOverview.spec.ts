import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { effectScope, ref } from 'vue'

import {
  fetchClusterOverview,
  fetchClusterTimeseries,
  fetchRunningJobsLive,
} from '@/api/joblens'
import type { ClusterOverview, ClusterTimeseries, JobLiveRow } from '@/api/types'
import { hasTimezoneSuffix, toISOWithTZ } from '@/domain/datetime'

import {
  DEFAULT_OVERVIEW_DASHBOARD,
} from '../defaultOverviewDashboard'
import {
  TS_PANEL_KEYS,
  buildTsPanels,
  useClusterOverview,
  type PanelData,
} from '../useClusterOverview'
import { planTimeseriesRequests } from '../queryPlanner'

// fixture 键契约与 backend/internal/vizapi jobs_test.go / jobs_ts_test.go 真实序列化同源；
// metrics 值序列元素 null = 该桶无样本（断线），composable 必须原样透传（禁止 ?? 0）。
const overviewFixture: ClusterOverview = {
  total: 5,
  stats: { total: 5, running: 3, idle: 1, holding: 1, completed: 0, other: 0 },
  by_job_type: [
    { name: 'jupyter', count: 2 },
    { name: 'simulation', count: 1 },
  ],
  by_host: [
    { name: 'node01', count: 2 },
    { name: 'node02', count: 1 },
  ],
  by_group: [
    { name: 'juno', count: 2 },
    { name: 'cms', count: 1 },
  ],
}

const liveRowsFixture: JobLiveRow[] = [
  {
    job_id: '21601.0', cluster_tag: 'tagA', owner: 'wzycc',
    job_type: 'jupyter', group: 'juno', host: 'node01',
    job_start_time: '2026-11-03T09:00:00+08:00',
    cpu_percent: 250, mem_mb: 2, connections: 2, pid: '4320',
    cpu_sample_time: '2026-11-03T09:00:10+08:00', net_sample_time: '2026-11-03T09:00:11+08:00',
  },
  {
    job_id: '21602.0', cluster_tag: 'tagA', owner: 'alice',
    job_type: 'simulation', group: 'cms', host: 'node02',
    job_start_time: '2026-11-03T09:30:00+08:00',
    cpu_percent: 0, mem_mb: 0, connections: 0, pid: '',
    cpu_sample_time: '', net_sample_time: '',
  },
]

// 时序 fixture 按 (collector, group_by) 组合组织：六个 ts 面板共享四个请求
// （ts_cpu/ts_mem 共用 cpumem|none，ts_gpu_util/ts_gpu_mem 共用 gpu|none）。
const tsFixtures: Record<string, ClusterTimeseries> = {
  'cpumem|none': {
    timestamps: ['t0', 't1', 't2'],
    metrics: {
      cpu_percent: { total: [12.5, null, 0] },
      mem_mb: { total: [2048, 4096, null] },
    },
  },
  'net|none': {
    timestamps: ['t0', 't1', 't2'],
    metrics: { connections: { total: [3, 5, null] } },
  },
  'gpu|none': {
    timestamps: ['t0', 't1', 't2'],
    metrics: {
      gpu_util: { total: [80, null, 20] },
      mem_mb: { total: [1024, 512, null] },
    },
  },
  'cpumem|host': {
    timestamps: ['t0', 't1', 't2'],
    metrics: {
      cpu_percent: {
        node01: [null, 30.5, 60],
        node02: [10, null, 20],
      },
    },
  },
}

const emptyTs: ClusterTimeseries = { timestamps: [], metrics: {} }

vi.mock('@/api/joblens', () => ({
  fetchClusterOverview: vi.fn(),
  fetchRunningJobsLive: vi.fn(),
  fetchClusterTimeseries: vi.fn(),
}))

/** fake timers 下的微任务冲刷：推进 0ms 并 await 排队的 promise 链 */
async function flush(): Promise<void> {
  await vi.advanceTimersByTimeAsync(0)
}

/** PanelData 联合类型收窄：none 模式单序列 */
function asSeries(value: PanelData['value']): (number | null)[] {
  if (!Array.isArray(value)) throw new Error('期望 none 模式序列，实为主机名记录')
  return value
}

/** PanelData 联合类型收窄：host 模式主机名记录 */
function asRecord(value: PanelData['value']): Record<string, (number | null)[]> {
  if (Array.isArray(value)) throw new Error('期望 host 模式记录，实为单序列')
  return value
}

interface DocumentStub {
  visibilityState: string
  fire: () => void
  listenerCount: () => number
}

/** node 环境下模拟 document 的 visibilitychange（composable 需页面隐藏暂停轮询） */
function stubDocument(): DocumentStub {
  let visibilityState = 'visible'
  const listeners = new Set<() => void>()
  vi.stubGlobal('document', {
    get visibilityState() {
      return visibilityState
    },
    addEventListener: (type: string, fn: () => void) => {
      if (type === 'visibilitychange') listeners.add(fn)
    },
    removeEventListener: (type: string, fn: () => void) => {
      if (type === 'visibilitychange') listeners.delete(fn)
    },
  })
  return {
    set visibilityState(value: string) {
      visibilityState = value
    },
    get visibilityState() {
      return visibilityState
    },
    fire: () => {
      for (const fn of [...listeners]) fn()
    },
    listenerCount: () => listeners.size,
  }
}

function tsCalls(): Array<Parameters<typeof fetchClusterTimeseries>[0]> {
  return vi.mocked(fetchClusterTimeseries).mock.calls.map(call => call[0])
}

/** host 模式时序调用（cpumem|host 单组合）与 none 模式调用分开检查预算参数 */
function hostCalls(): Array<Parameters<typeof fetchClusterTimeseries>[0]> {
  return tsCalls().filter(call => call.groupBy === 'host')
}

function noneCalls(): Array<Parameters<typeof fetchClusterTimeseries>[0]> {
  return tsCalls().filter(call => call.groupBy === 'none')
}

/** 默认时序 mock：按 (collector, group_by) 查 fixture，未注册组合报错（测试内恢复失败注入后复用） */
function respondWithTsFixtures(): void {
  vi.mocked(fetchClusterTimeseries).mockImplementation(async (params) => {
    const ts = tsFixtures[`${params.collector}|${params.groupBy}`]
    if (!ts) throw new Error(`意外时序参数组合: ${params.collector}|${params.groupBy}`)
    return ts
  })
}

describe('useClusterOverview', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-11-03T12:00:00'))
    vi.mocked(fetchClusterOverview).mockResolvedValue(overviewFixture)
    vi.mocked(fetchRunningJobsLive).mockResolvedValue(liveRowsFixture)
    respondWithTsFixtures()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  it('start 后拉全量数据：overview/live 填充、六个 ts 键齐全、形状转换正确', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()

    expect(fetchClusterOverview).toHaveBeenCalledWith('c1')
    expect(fetchRunningJobsLive).toHaveBeenCalledWith('c1')
    expect(composable.overview.value).toEqual(overviewFixture)
    expect(composable.liveJobs.value).toEqual(liveRowsFixture)
    expect(Object.keys(composable.tsPanels.value).sort())
      .toEqual([...TS_PANEL_KEYS].sort())
  })

  it('六个 ts 面板的数据源与 brief 对齐：none 模式取 total、host 模式取主机名记录', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()

    const calls = tsCalls()
    expect(calls).toHaveLength(4)
    expect(new Set(calls.map(c => `${c.collector}|${c.groupBy}`)))
      .toEqual(new Set(['cpumem|none', 'net|none', 'gpu|none', 'cpumem|host']))
    // 1h 窗：interval 60s、窗长恰好 1h、from/to 带时区偏移（domain/datetime 生成）
    for (const call of calls) {
      expect(call.interval).toBe('60s')
      expect(new Date(call.to).getTime() - new Date(call.from).getTime()).toBe(3_600_000)
      expect(hasTimezoneSuffix(call.from)).toBe(true)
      expect(hasTimezoneSuffix(call.to)).toBe(true)
      expect(call.from).toBe(toISOWithTZ(new Date('2026-11-03T11:00:00')))
      expect(call.to).toBe(toISOWithTZ(new Date('2026-11-03T12:00:00')))
    }

    // none 模式：metrics[metric].total 原样透传
    expect(composable.tsPanels.value.ts_cpu).toEqual({
      timestamp: ['t0', 't1', 't2'],
      value: [12.5, null, 0],
    })
    expect(composable.tsPanels.value.ts_mem).toEqual({
      timestamp: ['t0', 't1', 't2'],
      value: [2048, 4096, null],
    })
    expect(composable.tsPanels.value.ts_conn).toEqual({
      timestamp: ['t0', 't1', 't2'],
      value: [3, 5, null],
    })
    // host 模式：整条 metrics[metric] 记录（键为主机名）原样透传
    expect(composable.tsPanels.value.ts_cpu_by_host).toEqual({
      timestamp: ['t0', 't1', 't2'],
      value: { node01: [null, 30.5, 60], node02: [10, null, 20] },
    })
    // GPU 两键存在且来自 gpu 采集器（fixture gpu|none）
    expect(composable.tsPanels.value.ts_gpu_util).toEqual({
      timestamp: ['t0', 't1', 't2'],
      value: [80, null, 20],
    })
    expect(composable.tsPanels.value.ts_gpu_mem).toEqual({
      timestamp: ['t0', 't1', 't2'],
      value: [1024, 512, null],
    })
    // null 契约红线：断线点原样保留，不得 ?? 0
    expect(asSeries(composable.tsPanels.value.ts_cpu.value)[1]).toBeNull()
    expect(asRecord(composable.tsPanels.value.ts_cpu_by_host.value).node01[0]).toBeNull()
  })

  it('30s 快照 / 60s 时序共用一个调度器：to 随真实时间推进', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    composable.start() // 重复 start 不得叠加定时器
    await flush()

    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4)
    const firstTo = tsCalls()[0].to

    await vi.advanceTimersByTimeAsync(29_999)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 未满 30s 不拉

    await vi.advanceTimersByTimeAsync(1)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2)
    expect(fetchRunningJobsLive).toHaveBeenCalledTimes(2)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4) // 时序 60s 拍未到

    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(3) // 60s 拍：快照照常
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8) // 时序 60s 拍重拉
    // 窗口 to 随真实时间推进（fake clock 前进了 60s）
    expect(tsCalls()[4].to).not.toBe(firstTo)
    expect(new Date(tsCalls()[4].to).getTime()).toBeGreaterThan(new Date(firstTo).getTime())
  })

  it('慢快照跨拍：在途跳拍不重叠不饥饿，迟到响应仍被采用，完成后恢复刷新', async () => {
    let resolveSlow!: (value: ClusterOverview) => void
    vi.mocked(fetchClusterOverview)
      .mockImplementationOnce(() => new Promise<ClusterOverview>(resolve => { resolveSlow = resolve })) // 首轮即慢
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 首轮在途

    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 在途：跳拍，不重叠、不 seq 作废

    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 仍在途：继续跳拍（不无限作废重发造成饥饿）

    resolveSlow(overviewFixture)
    await flush()
    expect(composable.overview.value).toEqual(overviewFixture) // 慢响应未被作废，正常落地

    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2) // 空闲后下一拍恢复刷新
  })

  it('慢时序跨 60s 拍：在途跳过不重叠，完成后下一 60s 拍恢复', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4)

    const deferred: Array<(value: ClusterTimeseries) => void> = []
    let deferAll = false
    vi.mocked(fetchClusterTimeseries).mockImplementation(async (params) => {
      if (deferAll) return new Promise<ClusterTimeseries>(resolve => { deferred.push(resolve) })
      const ts = tsFixtures[`${params.collector}|${params.groupBy}`]
      if (!ts) throw new Error(`意外时序参数组合: ${params.collector}|${params.groupBy}`)
      return ts
    })
    deferAll = true
    await vi.advanceTimersByTimeAsync(60_000)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8) // 60s 拍发出 4 个在途请求

    await vi.advanceTimersByTimeAsync(60_000)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8) // 仍在途：下一 60s 拍跳过，不重叠

    for (const resolve of deferred.splice(0)) resolve(emptyTs)
    await flush()
    expect(composable.tsError.value).toBeNull() // 迟到时序响应正常落地

    await vi.advanceTimersByTimeAsync(60_000)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(12) // 空闲后 60s 拍恢复
  })

  it('时序失败后 60s 拍自动重试恢复（不再依赖档位/集群变化）', async () => {
    vi.mocked(fetchClusterTimeseries).mockRejectedValue(new Error('es down'))
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(composable.tsError.value).toBe('时序加载失败（4/4 组合）')

    respondWithTsFixtures()
    await vi.advanceTimersByTimeAsync(60_000)
    await flush()
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8) // 下一拍重试
    expect(composable.tsError.value).toBeNull() // 恢复后清除
  })

  it('恢复可见立即全量加载（快照+时序），隐藏期间无新增', async () => {
    const doc = stubDocument()
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4)

    doc.visibilityState = 'hidden'
    doc.fire()
    await vi.advanceTimersByTimeAsync(300_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 隐藏暂停：无新增快照
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4) // 隐藏暂停：无新增时序

    doc.visibilityState = 'visible'
    doc.fire()
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2) // 恢复立即拉快照
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8) // 恢复立即补拉时序（全量）
    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(3) // 节奏恢复
    composable.stop()
    expect(doc.listenerCount()).toBe(0)
  })

  it('stop 后在途快照结果无效：不写入数据、不恢复轮询', async () => {
    let resolveSlow!: (value: ClusterOverview) => void
    vi.mocked(fetchClusterOverview)
      .mockResolvedValueOnce(overviewFixture)
      .mockImplementationOnce(() => new Promise<ClusterOverview>(resolve => { resolveSlow = resolve }))
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(composable.overview.value).toEqual(overviewFixture)

    await vi.advanceTimersByTimeAsync(30_000) // 第二轮慢请求在途
    composable.stop()
    resolveSlow({ ...overviewFixture, total: 999 })
    await flush()
    expect(composable.overview.value).toEqual(overviewFixture) // stop 作废在途结果，不覆盖

    await vi.advanceTimersByTimeAsync(120_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2) // stop 后无新增轮询
    expect(composable.loading.value).toBe(false)
  })

  it('timeseriesRange 变更即重拉时序：6h→5m、24h→15m，窗长与参数组合正确', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(tsCalls()).toHaveLength(4)

    composable.timeseriesRange.value = '6h'
    await flush()
    let calls = tsCalls().slice(4)
    expect(calls).toHaveLength(4)
    for (const call of calls) {
      expect(call.interval).toBe('5m')
      expect(new Date(call.to).getTime() - new Date(call.from).getTime()).toBe(21_600_000)
    }
    expect(new Set(calls.map(c => `${c.collector}|${c.groupBy}`)))
      .toEqual(new Set(['cpumem|none', 'net|none', 'gpu|none', 'cpumem|host']))

    composable.timeseriesRange.value = '24h'
    await flush()
    calls = tsCalls().slice(8)
    expect(calls).toHaveLength(4)
    for (const call of calls) {
      expect(call.interval).toBe('15m')
      expect(new Date(call.to).getTime() - new Date(call.from).getTime()).toBe(86_400_000)
    }
    // overview/live 不随 range 变更重拉
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
  })

  it('cluster 变更重拉全部数据（含时序），参数带新集群名', async () => {
    const clusterName = ref('c1')
    const composable = useClusterOverview(clusterName)
    composable.start()
    await flush()

    clusterName.value = 'c2'
    await flush()
    expect(fetchClusterOverview).toHaveBeenLastCalledWith('c2')
    expect(fetchRunningJobsLive).toHaveBeenLastCalledWith('c2')
    for (const call of tsCalls().slice(4)) expect(call.clusterName).toBe('c2')
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8)
  })

  it('stop 后轮询停止；重复 stop 幂等，start 可重启', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)

    composable.stop()
    composable.stop()
    await vi.advanceTimersByTimeAsync(120_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4)

    composable.start()
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8)
  })

  it('卸载自清理兜底：宿主 effect scope 销毁即 stop，无需消费方显式调用', async () => {
    const doc = stubDocument()
    const scope = effectScope()
    scope.run(() => {
      useClusterOverview(ref('c1')).start()
    })
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
    expect(doc.listenerCount()).toBe(1)

    // 组件卸载在 Vue 内部等价于宿主 effect scope 终止（useDetailStream/useDetailTime 同一约定）；
    // 此后 30s 轮询与 document 监听必须随作用域消失，否则卸载页面后永久存活
    scope.stop()
    await vi.advanceTimersByTimeAsync(90_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 卸载后不再轮询
    expect(doc.listenerCount()).toBe(0) // visibilitychange 监听已移除
  })

  it('页面隐藏暂停轮询、恢复可见立即拉一轮并恢复节奏', async () => {
    const doc = stubDocument()
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(doc.listenerCount()).toBe(1)

    doc.visibilityState = 'hidden'
    doc.fire()
    await vi.advanceTimersByTimeAsync(300_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 隐藏期间不轮询

    doc.visibilityState = 'visible'
    doc.fire()
    await flush()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2) // 恢复立即拉
    await vi.advanceTimersByTimeAsync(30_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(3) // 节奏恢复

    composable.stop()
    expect(doc.listenerCount()).toBe(0) // stop 移除 visibility 监听
  })

  it('拉取失败保留旧数据、error 带上下文；恢复成功后 error 清除', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(composable.error.value).toBeNull()

    vi.mocked(fetchClusterOverview).mockRejectedValueOnce(new Error('boom'))
    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(composable.error.value).toContain('集群总览')
    expect(composable.error.value).toContain('boom')
    expect(composable.overview.value).toEqual(overviewFixture) // 旧数据保留
    expect(composable.liveJobs.value).toEqual(liveRowsFixture)
    expect(composable.loading.value).toBe(false)

    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(composable.error.value).toBeNull()
    expect(composable.overview.value).toEqual(overviewFixture)
  })

  it('liveLoaded：首次 running_jobs_live 成功后置 true，后续失败不回退', async () => {
    const composable = useClusterOverview(ref('c1'))
    expect(composable.liveLoaded.value).toBe(false) // 初始未加载
    composable.start()
    await flush()
    expect(composable.liveLoaded.value).toBe(true)

    // 后续轮询失败：旧 live 数据保留，liveLoaded 不回退（失败后的空表 ≠ 未加载）
    vi.mocked(fetchRunningJobsLive).mockRejectedValueOnce(new Error('boom'))
    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(composable.error.value).toContain('实时作业')
    expect(composable.error.value).toContain('boom')
    expect(composable.liveJobs.value).toEqual(liveRowsFixture)
    expect(composable.liveLoaded.value).toBe(true)
  })

  it('时序部分组合失败：tsError 记 N/M、失败组合保留旧面板数据；全部成功清 null', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(composable.tsError.value).toBeNull()

    // 仅 gpu 组合失败（1/4）：gpu 两面板保留旧数据（不静默清空），成功组合照常覆盖
    const previousGpuUtil = composable.tsPanels.value.ts_gpu_util
    const previousGpuMem = composable.tsPanels.value.ts_gpu_mem
    vi.mocked(fetchClusterTimeseries).mockImplementation(async (params) => {
      if (params.collector === 'gpu') throw new Error('bucket budget exceeded')
      const ts = tsFixtures[`${params.collector}|${params.groupBy}`]
      if (!ts) throw new Error(`意外时序参数组合: ${params.collector}|${params.groupBy}`)
      return ts
    })
    composable.timeseriesRange.value = '6h'
    await flush()
    expect(composable.tsError.value).toBe('时序加载失败（1/4 组合）')
    expect(composable.tsPanels.value.ts_gpu_util).toEqual(previousGpuUtil)
    expect(composable.tsPanels.value.ts_gpu_mem).toEqual(previousGpuMem)
    expect(composable.tsPanels.value.ts_cpu.timestamp).toEqual(['t0', 't1', 't2']) // 成功组合语义不变

    // 全部成功：清 null，面板恢复照常合并
    respondWithTsFixtures()
    composable.timeseriesRange.value = '24h'
    await flush()
    expect(composable.tsError.value).toBeNull()
    expect(composable.tsPanels.value.ts_gpu_util.timestamp).toEqual(['t0', 't1', 't2'])
  })

  // ---- F4 跨集群隔离与 partial ----

  it('切到 B 后 B 首拉失败：B 名下无 A 的任何数据，liveLoaded 复位、错误真实', async () => {
    const clusterName = ref('c1')
    const composable = useClusterOverview(clusterName)
    composable.start()
    await flush()
    // A 成功落地
    expect(composable.overview.value).toEqual(overviewFixture)
    expect(composable.liveJobs.value).toEqual(liveRowsFixture)
    expect(Object.keys(composable.tsPanels.value)).toHaveLength(6)

    vi.mocked(fetchClusterOverview).mockRejectedValueOnce(new Error('B overview down'))
    vi.mocked(fetchRunningJobsLive).mockRejectedValueOnce(new Error('B live down'))
    vi.mocked(fetchClusterTimeseries).mockRejectedValue(new Error('B ts down'))
    clusterName.value = 'c2'
    await flush()

    expect(composable.overview.value).toBeNull() // 不把 A 展示在 B 名下
    expect(composable.liveJobs.value).toEqual([])
    expect(composable.liveLoaded.value).toBe(false) // 页面层据此进入首拉失败整页错误态
    // B 首拉失败的 panel 状态真实：空容器（无 A 的曲线数据），伴随 tsError 告警
    expect(composable.tsPanels.value.ts_cpu).toEqual({ timestamp: [], value: [] })
    expect(composable.tsPanels.value.ts_cpu_by_host).toEqual({ timestamp: [], value: {} })
    expect(composable.snapshotError.value).toContain('B overview down')
    expect(composable.snapshotError.value).toContain('B live down')
    expect(composable.tsError.value).toContain('4/4')
  })

  it('迟到 A 响应不覆盖 B：A 慢快照在切簇后落地被作废', async () => {
    const clusterName = ref('c1')
    const bOverview: ClusterOverview = {
      total: 9,
      stats: { total: 9, running: 4, idle: 3, holding: 2, completed: 0, other: 0 },
      by_job_type: [], by_host: [], by_group: [],
    }
    let resolveSlowA!: (value: ClusterOverview) => void
    vi.mocked(fetchClusterOverview)
      .mockImplementationOnce(() => new Promise<ClusterOverview>(resolve => { resolveSlowA = resolve }))
    const composable = useClusterOverview(clusterName)
    composable.start()
    await flush()
    expect(composable.overview.value).toBeNull() // A 在途尚未写入

    vi.mocked(fetchClusterOverview).mockResolvedValue(bOverview)
    clusterName.value = 'c2'
    await flush()
    expect(composable.overview.value).toEqual(bOverview) // B 已落地

    resolveSlowA({ ...overviewFixture, total: 777 })
    await flush()
    expect(composable.overview.value).toEqual(bOverview) // 迟到的 A 响应不覆盖 B
    expect(composable.liveJobs.value).toEqual(liveRowsFixture) // live 同属 B
  })

  it('partial=true 持续告警、恢复完整快照后解除（overviewPartial 透出）', async () => {
    const composable = useClusterOverview(ref('c1'))
    vi.mocked(fetchClusterOverview).mockResolvedValue({ ...overviewFixture, partial: true })
    composable.start()
    await flush()
    expect(composable.overviewPartial.value).toBe(true)
    expect(composable.overview.value?.total).toBe(5) // 部分口径数据仍真实展示（伴随告警）

    vi.mocked(fetchClusterOverview).mockResolvedValue(overviewFixture) // 恢复完整
    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(composable.overviewPartial.value).toBe(false) // 解除
  })

  it('首次 overview 失败但 live 成功：snapshotError 独立透出，error 不被 fatal 独占', async () => {
    vi.mocked(fetchClusterOverview).mockRejectedValue(new Error('net down'))
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(composable.snapshotError.value).toContain('net down') // 页面非致命告警的数据源
    expect(composable.liveLoaded.value).toBe(true)
    expect(composable.liveJobs.value).toEqual(liveRowsFixture)

    vi.mocked(fetchClusterOverview).mockResolvedValue(overviewFixture)
    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(composable.snapshotError.value).toBeNull() // 恢复后解除，不静默陈旧
  })

  // ---- fix1 验收回归（控制器 controller-lifecycle.spec.ts 三例迁入 + 覆盖补齐）----

  it('stop 在首轮快照在途时：快照 resolve 后链终止，0 时序请求、0 数据写回', async () => {
    let resolveSnapshot!: (value: ClusterOverview) => void
    vi.mocked(fetchClusterOverview).mockImplementationOnce(
      () => new Promise<ClusterOverview>(resolve => { resolveSnapshot = resolve }),
    )
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    composable.stop()
    resolveSnapshot(overviewFixture) // 迟到的首轮快照
    await flush()

    expect(fetchClusterTimeseries).not.toHaveBeenCalled() // 旧链不得复活发出时序请求
    expect(composable.tsPanels.value).toEqual({})
    await vi.advanceTimersByTimeAsync(120_000) // 此后也无任何轮询复活
    expect(fetchClusterTimeseries).not.toHaveBeenCalled()
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 仅初始那一次，无新请求
  })

  it('切簇即时作废旧时序：B 快照在途时 A 的迟到时序不写回 B 名下（含 ABA 隔离）', async () => {
    const deferred: Array<(value: ClusterTimeseries) => void> = []
    vi.mocked(fetchClusterTimeseries).mockImplementation(
      () => new Promise<ClusterTimeseries>(resolve => { deferred.push(resolve) }),
    )
    const clusterName = ref('c1')
    const composable = useClusterOverview(clusterName)
    composable.start()
    await flush()
    expect(deferred).toHaveLength(4) // A 的四个时序请求在途

    vi.mocked(fetchClusterOverview).mockImplementationOnce(() => new Promise<ClusterOverview>(() => {})) // B 快照恒挂起
    clusterName.value = 'c2' // 切 B：A 时序必须立即失效（不等 B 快照完成）
    await flush()
    expect(composable.tsPanels.value).toEqual({}) // 重置后保持空（B 数据未到）
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4) // B 快照挂起，B 时序未发出

    for (const resolve of deferred.splice(0)) {
      resolve({ timestamps: ['A-only'], metrics: { cpu_percent: { total: [987] } } })
    }
    await flush()
    expect(composable.tsPanels.value).toEqual({}) // A-only 数据不得写进 B
    composable.stop()
  })

  it('同簇快照失败后 host 估计回退 1000，恢复成功后回到快照 total（fix1 必修3）', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(composable.hostPlan.value?.refEstimate).toBe(5)

    vi.mocked(fetchClusterOverview).mockRejectedValue(new Error('down'))
    await vi.advanceTimersByTimeAsync(30_000) // 同簇刷新失败（UI 保留旧 overview）
    await flush()
    composable.timeseriesRange.value = '6h' // 触发重新规划
    await flush()
    expect(composable.hostPlan.value?.refEstimate).toBe(1000) // 失败快照不得当 fresh 证据

    vi.mocked(fetchClusterOverview).mockResolvedValue(overviewFixture)
    await vi.advanceTimersByTimeAsync(30_000) // 恢复成功
    await flush()
    composable.timeseriesRange.value = '1h'
    await flush()
    expect(composable.hostPlan.value?.refEstimate).toBe(5) // 恢复后正常估计回来
  })

  it('live 单独失败而 overview 成功：host 估计不受牵连（仍用快照 total）', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()

    vi.mocked(fetchRunningJobsLive).mockRejectedValue(new Error('live down'))
    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(composable.snapshotError.value).toContain('实时作业')

    composable.timeseriesRange.value = '6h'
    await flush()
    expect(composable.hostPlan.value?.refEstimate).toBe(5) // overview 成功即 fresh，不变保守
  })

  it('旧时序 finally 晚到不解锁新请求 in-flight：慢 B 不被下一拍重叠作废（fix1 必修4）', async () => {
    const deferred: Array<(value: ClusterTimeseries) => void> = []
    vi.mocked(fetchClusterTimeseries).mockImplementation(
      () => new Promise<ClusterTimeseries>(resolve => { deferred.push(resolve) }),
    )
    const clusterName = ref('c1')
    const composable = useClusterOverview(clusterName)
    composable.start()
    await flush()
    expect(deferred).toHaveLength(4) // A 时序在途（owner=A）

    clusterName.value = 'c2' // 切 B：B 快照成功后 B 时序在途（owner=B）
    await flush()
    expect(deferred).toHaveLength(8) // A4 + B4

    for (let i = 0; i < 4; i++) {
      const resolveA = deferred.shift()
      resolveA?.(emptyTs) // A 先落地（旧 finally 晚到）
    }
    await flush()
    expect(composable.tsPanels.value).toEqual({}) // A 数据被 epoch 作废，面板保持重置空态（B 在途）

    // B 仍在途：60s 拍必须跳过（旧 finally 不得误清 B 的 in-flight 造成重叠作废）
    await vi.advanceTimersByTimeAsync(60_000)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8) // 不重叠

    for (const resolve of deferred.splice(0)) resolve(emptyTs) // B 落地
    await flush()
    expect(composable.tsError.value).toBeNull() // 慢 B 正常应用，不饥饿
    composable.stop()
  })

  // ---- fix1 followup 重启节奏（controller-race-extended 第3例迁入）----

  it('奇数拍后 stop→start 重启：重启即全量首拉，之后满 60s 才周期重拉时序', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    await vi.advanceTimersByTimeAsync(30_000) // 第 1 拍（奇数）：只刷快照
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4)

    composable.stop()
    composable.start() // 重启：loadAll 全量首拉（含时序）
    await flush()
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(8)
    const started = vi.mocked(fetchClusterTimeseries).mock.calls.length

    await vi.advanceTimersByTimeAsync(30_000) // 重启后第 1 拍（奇数）：不得提前周期重拉时序
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(started)

    await vi.advanceTimersByTimeAsync(30_000) // 满 60s：周期重拉恢复
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(started + 4)
    composable.stop()
  })

  it('时序在途响应被更新的请求作废：迟到响应不覆盖新数据', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()

    let resolveStale!: (value: ClusterTimeseries) => void
    vi.mocked(fetchClusterTimeseries).mockImplementationOnce(
      () => new Promise<ClusterTimeseries>(resolve => {
        resolveStale = resolve
      }),
    )
    // 两次切换之间必须 flush：watcher 任务在同一微任务队列去重，
    // 同步连改两次只会触发一次 watcher
    composable.timeseriesRange.value = '6h' // 发出 deferred 请求（旧的 6h 响应）
    await flush()
    composable.timeseriesRange.value = '1h' // 立即再切回，发出新请求并完成
    await flush()
    expect(tsCalls()).toHaveLength(12) // 4 + 4 + 4

    resolveStale({
      timestamps: ['stale-ts'],
      metrics: { cpu_percent: { total: [999] } },
    })
    await flush()
    // 迟到的 6h 响应不得覆盖 1h 数据
    expect(composable.tsPanels.value.ts_cpu).toEqual({
      timestamp: ['t0', 't1', 't2'],
      value: [12.5, null, 0],
    })
  })

  // ---- F2 host 预算适配：参数规划消费当前集群快照 total，none 曲线参数不受影响 ----

  it('host 参数按当前集群快照 total 规划：53 条 1h 窗降级 90s/Top20，none 保持 60s', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue({
      ...overviewFixture,
      total: 53,
      stats: { ...overviewFixture.stats, total: 53 },
    })
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()

    const host = hostCalls()
    expect(host).toHaveLength(1)
    expect(host[0].interval).toBe('90s')
    expect(host[0].topN).toBe(20)
    expect(host[0].clusterName).toBe('c1')
    for (const call of noneCalls()) {
      expect(call.interval).toBe('60s') // none 曲线不被 host 降级改变
      expect(call.topN).toBeUndefined()
    }
    expect(composable.hostPlan.value).toEqual({
      interval: '90s', topN: 20, degraded: true, unsupported: false, refEstimate: 53,
    })
  })

  it('6h 窗 44 条 host 降级 10m/Top20（1h 窗同规模不降级，档位粒度独立）', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue({
      ...overviewFixture,
      total: 44,
      stats: { ...overviewFixture.stats, total: 44 },
    })
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(hostCalls()[0].interval).toBe('60s') // 44 条在 1h 窗预算内，host 不降级

    composable.timeseriesRange.value = '6h'
    await flush()
    expect(hostCalls()).toHaveLength(2)
    expect(hostCalls()[1].interval).toBe('10m') // 6h 窗 44 条超预算，加粗到 10m
    expect(hostCalls()[1].topN).toBe(20)
    expect(composable.hostPlan.value).toEqual({
      interval: '10m', topN: 20, degraded: true, unsupported: false, refEstimate: 44,
    })
  })

  it('24h 窗 33 条 host 降级 20m/Top20', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue({
      ...overviewFixture,
      total: 33,
      stats: { ...overviewFixture.stats, total: 33 },
    })
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    composable.timeseriesRange.value = '24h'
    await flush()
    expect(hostCalls()).toHaveLength(2)
    expect(hostCalls()[1].interval).toBe('20m')
    expect(hostCalls()[1].topN).toBe(20)
    expect(composable.hostPlan.value).toEqual({
      interval: '20m', topN: 20, degraded: true, unsupported: false, refEstimate: 33,
    })
  })

  it('空集群（total=0）：host 保持缺省粒度与 Top20，不降级', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue({
      ...overviewFixture,
      total: 0,
      stats: { ...overviewFixture.stats, total: 0 },
    })
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(hostCalls()[0].interval).toBe('60s')
    expect(hostCalls()[0].topN).toBe(20)
    expect(composable.hostPlan.value).toEqual({
      interval: '60s', topN: 20, degraded: false, unsupported: false, refEstimate: 0,
    })
  })

  it('快照失败：host 用 1000 保守上界规划，不拿旧集群/旧快照值', async () => {
    vi.mocked(fetchClusterOverview).mockRejectedValue(new Error('snapshot down'))
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(hostCalls()[0].interval).toBe('30m') // 1h 窗 @1000 条：30m/Top20 满足预算
    expect(hostCalls()[0].topN).toBe(20)
    expect(composable.hostPlan.value).toEqual({
      interval: '30m', topN: 20, degraded: true, unsupported: false, refEstimate: 1000,
    })
  })

  it('快照 partial=true：total 口径不完整，host 规划按快照不可用（1000 保守上界）', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue({
      ...overviewFixture,
      total: 3,
      stats: { ...overviewFixture.stats, total: 3 },
      partial: true,
    })
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(hostCalls()[0].interval).toBe('30m')
    expect(composable.hostPlan.value).toEqual({
      interval: '30m', topN: 20, degraded: true, unsupported: false, refEstimate: 1000,
    })
  })

  it('total 超过 1000：不发送 host 请求（服务端授权配对上限），none 照常且不计失败', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue({
      ...overviewFixture,
      total: 1200,
      stats: { ...overviewFixture.stats, total: 1200 },
    })
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(hostCalls()).toHaveLength(0) // 明确支持限制，不发必然被拒的请求
    expect(noneCalls()).toHaveLength(3)
    expect(composable.hostPlan.value?.unsupported).toBe(true)
    expect(composable.hostPlan.value?.refEstimate).toBe(1200)
    expect(composable.tsError.value).toBeNull() // unsupported 是规划限制，非请求失败
  })

  it('集群切换后新快照失败：host 规划用 1000，不拿上一集群 total', async () => {
    const clusterName = ref('c1')
    vi.mocked(fetchClusterOverview)
      .mockResolvedValueOnce({ ...overviewFixture, total: 53, stats: { ...overviewFixture.stats, total: 53 } })
      .mockRejectedValueOnce(new Error('B snapshot down'))
    const composable = useClusterOverview(clusterName)
    composable.start()
    await flush()
    expect(composable.hostPlan.value?.refEstimate).toBe(53)

    clusterName.value = 'c2'
    await flush()
    expect(composable.hostPlan.value).toEqual({
      interval: '30m', topN: 20, degraded: true, unsupported: false, refEstimate: 1000,
    })
  })

  // ---- Task2 组维度：TS specs/keys 由默认面板定义推导；维度是客户端 viewstate ----

  /** Slurm 集群 overview fixture（Task1 wire：三维 + 恒默认 slurm_unix_group） */
  const slurmGroupOverview: ClusterOverview = {
    ...overviewFixture,
    scheduler_type: 'slurm',
    default_group_dimension: 'slurm_unix_group',
    group_dimensions: [
      { id: 'slurm_unix_group', label: 'Unix组', source: 'group_name', items: [{ name: 'physics', count: 1 }], total: 1, covered_count: 1, missing_count: 0, other_count: 0 },
      { id: 'slurm_account', label: '计费账户', source: 'account', items: [{ name: 'gpupwa', count: 1 }], total: 1, covered_count: 1, missing_count: 0, other_count: 0 },
      { id: 'slurm_unix_gid', label: 'Unix组ID', source: 'group_id', items: [{ name: '290', count: 1 }], total: 1, covered_count: 1, missing_count: 0, other_count: 0 },
    ],
  }

  /** Condor 集群 overview fixture（INK 形态：默认 condor_acct_group） */
  const condorInkOverview: ClusterOverview = {
    ...overviewFixture,
    scheduler_type: 'condor',
    default_group_dimension: 'condor_acct_group',
    group_dimensions: [
      { id: 'condor_real_group', label: '实验组', source: 'HepJob_RealGroup', items: [], total: 2, covered_count: 0, missing_count: 2, other_count: 0 },
      { id: 'condor_acct_group', label: '计费组', source: 'AcctGroup', items: [{ name: 'BES.physics.default', count: 2 }], total: 2, covered_count: 2, missing_count: 0, other_count: 0 },
    ],
  }

  it('TS 面板键由默认面板定义推导：与 DEFAULT_OVERVIEW_DASHBOARD 的 ts 面板 id 一致（不维护第二份）', () => {
    const dashboardTsIds = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels
      .filter(p => p.type === 'line' || p.type === 'stat' || p.type === 'text')
      .map(p => p.id)
    expect([...TS_PANEL_KEYS].sort()).toEqual([...dashboardTsIds].sort())
  })

  it('组维度：默认取后端 default_group_dimension；用户切换为纯 viewstate（不发新请求）', async () => {
    vi.mocked(fetchClusterOverview).mockResolvedValue(slurmGroupOverview)
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(composable.groupDimension.value).toBe('slurm_unix_group')

    const overviewCalls = vi.mocked(fetchClusterOverview).mock.calls.length
    const tsCallsBefore = vi.mocked(fetchClusterTimeseries).mock.calls.length
    composable.selectedGroupDimension.value = 'slurm_account'
    await flush()
    expect(composable.groupDimension.value).toBe('slurm_account')
    // 纯本地计算：维度切换不触发任何新请求
    expect(vi.mocked(fetchClusterOverview).mock.calls.length).toBe(overviewCalls)
    expect(vi.mocked(fetchClusterTimeseries).mock.calls.length).toBe(tsCallsBefore)

    // GID 维度同样可选（切 account/GID 显示 gpupwa/290 的数据面在 panelDispatch/表格层）
    composable.selectedGroupDimension.value = 'slurm_unix_gid'
    expect(composable.groupDimension.value).toBe('slurm_unix_gid')
  })

  it('组维度：同簇轮询不重置用户选择；切簇重置回新簇后端 default（A→B 不残留 A 的选择）', async () => {
    const clusterName = ref('c1')
    vi.mocked(fetchClusterOverview).mockResolvedValue(slurmGroupOverview)
    const composable = useClusterOverview(clusterName)
    composable.start()
    await flush()
    composable.selectedGroupDimension.value = 'slurm_unix_gid'
    expect(composable.groupDimension.value).toBe('slurm_unix_gid')

    await vi.advanceTimersByTimeAsync(30_000)
    await flush()
    expect(composable.groupDimension.value).toBe('slurm_unix_gid') // 轮询保留选择

    vi.mocked(fetchClusterOverview).mockResolvedValue(condorInkOverview)
    clusterName.value = 'c2'
    await flush()
    // slurm_unix_gid 不在 condor 维度集合内：回退 condor default（selection 已随切簇重置）
    expect(composable.groupDimension.value).toBe('condor_acct_group')

    // 回到 c1（A→B→A）：旧选择已被切簇清理，生效维度是 c1 的 default 而非旧选择
    vi.mocked(fetchClusterOverview).mockResolvedValue(slurmGroupOverview)
    clusterName.value = 'c1'
    await flush()
    expect(composable.groupDimension.value).toBe('slurm_unix_group')
    composable.stop()
  })

  it('旧响应（无新维度键）：groupDimension null；用户残留选择不生效', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    await flush()
    expect(composable.groupDimension.value).toBeNull()
    composable.selectedGroupDimension.value = 'slurm_account'
    expect(composable.groupDimension.value).toBeNull() // 无维度集合可校验，不猜
  })

  it('buildTsPanels：合成同源新指标面板 binding 沿用 cpumem|none，缺 metric 空容器不补 0，null 保留', () => {
    const dashboardPanels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels
    const cpuPanel = dashboardPanels.find(p => p.id === 'ts_cpu')!
    const clonedPanels = [...dashboardPanels, { ...cpuPanel, id: 'extra-cpu', metric: { collector: 'cpumem', output: 'new_metric' } }] as typeof dashboardPanels
    const plan = planTimeseriesRequests(clonedPanels)
    expect(plan.requests).toHaveLength(4)
    const extraBinding = plan.bindings.find(b => b.key === 'extra-cpu')
    expect(extraBinding, '新 binding 存在').toBeDefined()
    expect(`${extraBinding!.request.collector}|${extraBinding!.request.groupBy}`).toBe('cpumem|none')

    const responses = new Map([
      ['cpumem|none', { timestamps: ['t0', 't1'], metrics: { cpu_percent: { total: [12.5, null] } } } as ClusterTimeseries],
    ])
    const result = buildTsPanels(plan, responses, {}, new Set())
    // 新 metric 缺数据：空容器（该采集器无此输出），不补 0
    expect(result['extra-cpu']).toEqual({ timestamp: ['t0', 't1'], value: [] })
    // 既有 metric：null 契约红线原样保留
    expect(result['ts_cpu']).toEqual({ timestamp: ['t0', 't1'], value: [12.5, null] })
    // host 绑定缺响应：空记录兜底
    expect(result['ts_cpu_by_host']).toEqual({ timestamp: [], value: {} })
  })

  it('buildTsPanels：失败组合（retainedCombos）保留旧面板，成功组合照常覆盖', () => {
    const plan = planTimeseriesRequests(DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels)
    const previous: Record<string, PanelData> = {
      ts_cpu: { timestamp: ['old'], value: [1] },
      ts_gpu_util: { timestamp: ['old-gpu'], value: [2] },
    }
    const responses = new Map([
      ['cpumem|none', { timestamps: ['t0'], metrics: { cpu_percent: { total: [5] } } } as ClusterTimeseries],
    ])
    const retained = new Set(['gpu|none'])
    const result = buildTsPanels(plan, responses, previous, retained)
    expect(result['ts_cpu']).toEqual({ timestamp: ['t0'], value: [5] })
    expect(result['ts_gpu_util']).toEqual(previous['ts_gpu_util']) // 失败组合旧数据保留
    expect(result['ts_gpu_util']).toBe(previous['ts_gpu_util'])
  })
})
