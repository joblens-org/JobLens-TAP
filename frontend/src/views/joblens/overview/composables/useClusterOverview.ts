/**
 * useClusterOverview - 集群总览页数据源（方案 v4.1 Task 7）。
 *
 * - 单定时器 30s 轮询 cluster_overview + running_jobs_live；
 *   cluster_timeseries 只在 start 初次与 timeseriesRange/cluster 变更时重拉。
 * - 页面隐藏（visibilitychange）暂停轮询，恢复可见立即拉一轮并恢复节奏。
 * - 宿主作用域销毁（组件卸载）时 onScopeDispose 自动 stop，消费方无需显式清理。
 * - 时序 null 契约红线：metrics 值序列元素 null = 该桶无样本（断线），
 *   转换只做键选取、原样透传，禁止 ?? 0 之类的补零。
 * - 六个 ts 面板共享四个请求：ts_cpu/ts_mem 共用 cpumem|none、
 *   ts_gpu_util/ts_gpu_mem 共用 gpu|none、ts_cpu_by_host 用 cpumem|host、ts_conn 用 net|none。
 * - liveLoaded：首次 running_jobs_live 成功即置 true 且不回退，消解 live 空数组的
 *   "未加载/真无作业"二义，是 jobs 面板骨架判定（isOverviewPanelPending）的依据。
 * - 任一 ts 组合失败：tsError 记「时序加载失败（N/M 组合）」供页面渲染警告条（非致命，
 *   不触发整页错误态）；失败组合面板保留旧数据（陈旧但可见告警），成功组合照常覆盖。
 */
import { computed, onScopeDispose, ref, watch, type Ref } from 'vue'

import {
  fetchClusterOverview,
  fetchClusterTimeseries,
  fetchRunningJobsLive,
} from '@/api/joblens'
import type { ClusterOverview, ClusterTimeseries, JobLiveRow } from '@/api/types'
import { toISOWithTZ } from '@/domain/datetime'

/** 时序窗口档位：窗 ≤24h、interval ∈[60s,1h]，与后端参数约束对齐 */
export type TimeseriesRange = '1h' | '6h' | '24h'

/** ts 面板数据体：none 模式 value 为单序列，host 模式 value 为主机名 → 序列记录 */
export interface PanelData {
  timestamp: string[]
  value: (number | null)[] | Record<string, (number | null)[]>
}

/** 六个 ts 面板键（与 DEFAULT_OVERVIEW_DASHBOARD 的 ts 面板 id 一致） */
export const TS_PANEL_KEYS = [
  'ts_cpu',
  'ts_mem',
  'ts_conn',
  'ts_cpu_by_host',
  'ts_gpu_util',
  'ts_gpu_mem',
] as const

export type TsPanelKey = (typeof TS_PANEL_KEYS)[number]

/** 轮询节奏 30s */
const POLL_INTERVAL_MS = 30_000

/** 档位 → 窗长与聚合粒度（桶数 60/72/96，均在 ES 预算内） */
const RANGE_WINDOWS: Record<TimeseriesRange, { windowMs: number; interval: string }> = {
  '1h': { windowMs: 3_600_000, interval: '60s' },
  '6h': { windowMs: 21_600_000, interval: '5m' },
  '24h': { windowMs: 86_400_000, interval: '15m' },
}

/** ts 面板 → (collector, group_by, metric) 数据源定义（与 brief 六键一致） */
interface TsPanelSpec {
  key: TsPanelKey
  collector: 'cpumem' | 'net' | 'gpu'
  groupBy: 'none' | 'host'
  metric: string
}

const TS_PANEL_SPECS: readonly TsPanelSpec[] = [
  { key: 'ts_cpu', collector: 'cpumem', groupBy: 'none', metric: 'cpu_percent' },
  { key: 'ts_mem', collector: 'cpumem', groupBy: 'none', metric: 'mem_mb' },
  { key: 'ts_conn', collector: 'net', groupBy: 'none', metric: 'connections' },
  { key: 'ts_cpu_by_host', collector: 'cpumem', groupBy: 'host', metric: 'cpu_percent' },
  { key: 'ts_gpu_util', collector: 'gpu', groupBy: 'none', metric: 'gpu_util' },
  { key: 'ts_gpu_mem', collector: 'gpu', groupBy: 'none', metric: 'mem_mb' },
]

/** 去重后的时序请求组合（六面板共享四请求） */
const TS_REQUEST_COMBOS: ReadonlyArray<Pick<TsPanelSpec, 'collector' | 'groupBy'>> =
  [...new Set(TS_PANEL_SPECS.map(spec => `${spec.collector}|${spec.groupBy}`))].map(key => {
    const [collector, groupBy] = key.split('|') as ['cpumem' | 'net' | 'gpu', 'none' | 'host']
    return { collector, groupBy }
  })

function errorMessage(reason: unknown): string {
  return reason instanceof Error ? reason.message : String(reason)
}

/** 由档位构造 from/to（domain/datetime 生成带时区偏移的 ISO）与 interval */
function timeseriesWindow(range: TimeseriesRange): { from: string; to: string; interval: string } {
  const { windowMs, interval } = RANGE_WINDOWS[range]
  const now = new Date()
  return {
    from: toISOWithTZ(new Date(now.getTime() - windowMs)),
    to: toISOWithTZ(now),
    interval,
  }
}

/** 时序响应 → 六面板形状：只做键选取与缺失兜底（空序列/空记录），null 元素原样保留。
 * 失败组合（failedCombos）在存在旧面板时保留旧数据：告警可见（tsError），面板不静默清空。 */
function buildTsPanels(
  responses: Map<string, ClusterTimeseries>,
  previous: Record<string, PanelData>,
  failedCombos: ReadonlySet<string>,
): Record<string, PanelData> {
  const panels: Record<string, PanelData> = {}
  for (const spec of TS_PANEL_SPECS) {
    const comboKey = `${spec.collector}|${spec.groupBy}`
    const fallback = previous[spec.key]
    if (failedCombos.has(comboKey) && fallback !== undefined) {
      panels[spec.key] = fallback
      continue
    }
    const ts = responses.get(comboKey)
    const series = ts?.metrics[spec.metric]
    panels[spec.key] = {
      timestamp: ts?.timestamps ?? [],
      // host 模式整条记录透传（键为主机名）；none 模式取 total 序列。
      // 缺失 metric 是"该采集器无数据"，兜底为空容器而非补零。
      value: spec.groupBy === 'host' ? (series ?? {}) : (series?.total ?? []),
    }
  }
  return panels
}

export function useClusterOverview(clusterName: Ref<string>) {
  const overview = ref<ClusterOverview | null>(null)
  const liveJobs = ref<JobLiveRow[]>([])
  // 首次 running_jobs_live 成功即置 true 且不回退：区分"未加载的空数组"与"真无作业"，
  // 供 jobs 面板骨架判定（panelDispatch isOverviewPanelPending）使用
  const liveLoaded = ref(false)
  const tsPanels = ref<Record<string, PanelData>>({})
  const timeseriesRange = ref<TimeseriesRange>('1h')
  const snapshotLoading = ref(false)
  const tsLoading = ref(false)
  const snapshotError = ref<string | null>(null)
  const tsError = ref<string | null>(null)

  const loading = computed(() => snapshotLoading.value || tsLoading.value)
  const error = computed(() => {
    const messages = [snapshotError.value, tsError.value].filter(Boolean)
    return messages.length > 0 ? messages.join('；') : null
  })

  let started = false
  let pollTimer: ReturnType<typeof setInterval> | null = null
  let visibilityCleanup: (() => void) | null = null
  // 请求序号：range/cluster 快速切换或 stop 时作废在途响应，防止迟到响应覆盖新数据
  let snapshotRequestSeq = 0
  let tsRequestSeq = 0

  /** cluster_overview + running_jobs_live 一轮快照 */
  async function loadSnapshot() {
    const requestId = ++snapshotRequestSeq
    snapshotLoading.value = true
    const [overviewResult, liveResult] = await Promise.allSettled([
      fetchClusterOverview(clusterName.value),
      fetchRunningJobsLive(clusterName.value),
    ])
    if (requestId !== snapshotRequestSeq) return // 已有更新一轮或已 stop
    const errors: string[] = []
    if (overviewResult.status === 'fulfilled') overview.value = overviewResult.value
    else errors.push(`集群总览加载失败: ${errorMessage(overviewResult.reason)}`)
    if (liveResult.status === 'fulfilled') {
      liveJobs.value = liveResult.value
      liveLoaded.value = true
    } else errors.push(`实时作业加载失败: ${errorMessage(liveResult.reason)}`)
    snapshotError.value = errors.length > 0 ? errors.join('；') : null
    snapshotLoading.value = false
  }

  /** 四个 (collector, group_by) 组合并发拉时序，按需作废迟到响应 */
  async function loadTimeseries() {
    const requestId = ++tsRequestSeq
    tsLoading.value = true
    const { from, to, interval } = timeseriesWindow(timeseriesRange.value)
    const settled = await Promise.allSettled(
      TS_REQUEST_COMBOS.map(({ collector, groupBy }) =>
        fetchClusterTimeseries({ clusterName: clusterName.value, collector, groupBy, from, to, interval })),
    )
    if (requestId !== tsRequestSeq) return // 已有更新请求或已 stop
    const responses = new Map<string, ClusterTimeseries>()
    const failedCombos = new Set<string>()
    settled.forEach((result, i) => {
      const combo = TS_REQUEST_COMBOS[i]
      if (result.status === 'fulfilled') {
        responses.set(`${combo.collector}|${combo.groupBy}`, result.value)
      } else {
        failedCombos.add(`${combo.collector}|${combo.groupBy}`)
      }
    })
    tsError.value = failedCombos.size === 0
      ? null
      : `时序加载失败（${failedCombos.size}/${TS_REQUEST_COMBOS.length} 组合）`
    tsPanels.value = buildTsPanels(responses, tsPanels.value, failedCombos)
    tsLoading.value = false
  }

  function loadAll(): Promise<void> {
    return Promise.all([loadSnapshot(), loadTimeseries()]).then(() => undefined)
  }

  function startPolling() {
    if (pollTimer !== null) return
    pollTimer = setInterval(() => {
      void loadSnapshot()
    }, POLL_INTERVAL_MS)
  }

  function stopPolling() {
    if (pollTimer !== null) {
      clearInterval(pollTimer)
      pollTimer = null
    }
  }

  function handleVisibilityChange() {
    if (!started) return
    // node 环境无 document（单测），浏览器下页面隐藏暂停、恢复立即补一轮快照
    if (typeof document === 'undefined') return
    if (document.visibilityState === 'hidden') {
      stopPolling()
    } else {
      startPolling()
      void loadSnapshot()
    }
  }

  function start() {
    if (started) return
    started = true
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibilityChange)
      visibilityCleanup = () => document.removeEventListener('visibilitychange', handleVisibilityChange)
    }
    if (typeof document === 'undefined' || document.visibilityState !== 'hidden') startPolling()
    void loadAll()
  }

  function stop() {
    if (!started) return
    started = false
    stopPolling()
    visibilityCleanup?.()
    visibilityCleanup = null
    snapshotRequestSeq++ // 作废在途响应
    tsRequestSeq++
    snapshotLoading.value = false
    tsLoading.value = false
  }

  watch(timeseriesRange, () => {
    if (started) void loadTimeseries()
  })
  watch(clusterName, () => {
    if (started) void loadAll()
  })

  // 自清理兜底：宿主作用域销毁（组件卸载）即 stop，与 useDetailStream/useDetailTime 的
  // onScopeDispose 约定一致，消费方无需再写 onUnmounted(stop)。
  // failSilently：单测在无活动 effect scope 下直接调用不告警；stop 有 started 守卫，未 start 时 no-op。
  onScopeDispose(stop, true)

  return {
    overview,
    liveJobs,
    liveLoaded,
    tsPanels,
    timeseriesRange,
    tsError,
    loading,
    error,
    start,
    stop,
  }
}
