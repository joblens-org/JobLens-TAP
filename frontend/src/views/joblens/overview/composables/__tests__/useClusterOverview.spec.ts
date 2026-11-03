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
  TS_PANEL_KEYS,
  useClusterOverview,
  type PanelData,
} from '../useClusterOverview'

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

  it('30s 单定时器轮询：每拍只拉 overview+live，时序不随 tick 重拉', async () => {
    const composable = useClusterOverview(ref('c1'))
    composable.start()
    composable.start() // 重复 start 不得叠加定时器
    await flush()

    expect(fetchClusterOverview).toHaveBeenCalledTimes(1)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4)

    await vi.advanceTimersByTimeAsync(29_999)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(1) // 未满 30s 不拉

    await vi.advanceTimersByTimeAsync(1)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(2)
    expect(fetchRunningJobsLive).toHaveBeenCalledTimes(2)
    expect(fetchClusterTimeseries).toHaveBeenCalledTimes(4) // 时序只在 range 变更时重拉

    await vi.advanceTimersByTimeAsync(30_000)
    expect(fetchClusterOverview).toHaveBeenCalledTimes(3)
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
})
