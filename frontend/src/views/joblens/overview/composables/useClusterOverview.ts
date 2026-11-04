/**
 * useClusterOverview - 集群总览页数据源（方案 v4.1 Task 7）。
 *
 * - 单定时器 30s 轮询：cluster_overview + running_jobs_live 每拍（30s）刷新，
 *   cluster_timeseries 每 2 拍（60s）周期重拉，另在 start 初次、
 *   timeseriesRange/cluster 变更、恢复可见时即时重拉；
 * - 页面隐藏（visibilitychange）暂停轮询，恢复可见立即拉全量并恢复节奏。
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
import type { ClusterOverview, ClusterTimeseries, GroupDimensionId, JobLiveRow } from '@/api/types'
import { toISOWithTZ } from '@/domain/datetime'

import { HOST_MAX_REFS, planHostParams, type HostParamsPlan } from './hostParams'
import { effectiveGroupDimension } from '../groupDimensions'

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

/** 轮询节奏 30s（单定时器）；时序每 TS_POLL_TICKS 拍刷新一次（30s×2=60s，F3） */
const POLL_INTERVAL_MS = 30_000
const TS_POLL_TICKS = 2

/** 档位 → 窗长与聚合粒度（桶数 60/72/96，均在 ES 预算内；intervalMs 供 host 预算规划） */
const RANGE_WINDOWS: Record<TimeseriesRange, { windowMs: number; interval: string; intervalMs: number }> = {
  '1h': { windowMs: 3_600_000, interval: '60s', intervalMs: 60_000 },
  '6h': { windowMs: 21_600_000, interval: '5m', intervalMs: 300_000 },
  '24h': { windowMs: 86_400_000, interval: '15m', intervalMs: 900_000 },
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

/** 由档位构造 from/to（domain/datetime 生成带时区偏移的 ISO）；interval 按 host/none 分别取 */
function timeseriesWindow(range: TimeseriesRange): { from: string; to: string } {
  const { windowMs } = RANGE_WINDOWS[range]
  const now = new Date()
  return {
    from: toISOWithTZ(new Date(now.getTime() - windowMs)),
    to: toISOWithTZ(now),
  }
}

/** 时序响应 → 六面板形状：只做键选取与缺失兜底（空序列/空记录），null 元素原样保留。
 * retainedCombos（请求失败或规划不支持）在存在旧面板时保留旧数据：告警/降级提示可见，
 * 面板不静默清空。 */
function buildTsPanels(
  responses: Map<string, ClusterTimeseries>,
  previous: Record<string, PanelData>,
  retainedCombos: ReadonlySet<string>,
): Record<string, PanelData> {
  const panels: Record<string, PanelData> = {}
  for (const spec of TS_PANEL_SPECS) {
    const comboKey = `${spec.collector}|${spec.groupBy}`
    const fallback = previous[spec.key]
    if (retainedCombos.has(comboKey) && fallback !== undefined) {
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
  // 当前集群快照是否为部分口径（partial=true：来源部分失败/截断）——页面持续告警直至恢复完整
  const overviewPartial = computed(() => overview.value?.partial === true)

  // ---- 组维度（Task2）：客户端 viewstate，不触发任何新请求 ----
  // 用户选择只在当前集群生效：切簇即重置（下方 watch），同簇轮询不重置；
  // 生效维度 = 用户选择（仍在响应维度集合内）否则后端 default_group_dimension，
  // 旧响应（无新键）恒 null，绝不从 live 截断行推断默认。
  const selectedGroupDimension = ref<GroupDimensionId | null>(null)
  const groupDimension = computed<GroupDimensionId | null>(() => effectiveGroupDimension(overview.value, selectedGroupDimension.value))

  let started = false
  let pollTimer: ReturnType<typeof setInterval> | null = null
  let visibilityCleanup: (() => void) | null = null
  // 请求代次模型（fix1 必修1/2/4）：
  // - snapshotSeq/tsSeq：各_tracker的请求序号，新请求即作废旧请求（乱序/快速切档保护）；
  // - lifecycleEpoch：stop 与切簇时递增的上下文代次，立即作废两个 tracker 的全部在途
  //   响应（切簇不等新快照完成；A→B→A 的 ABA 亦被 epoch 单调性隔离）；
  // - in-flight 归属用 owner token 记录：只有当前 owner 的 finally 能释放标志，
  //   旧请求晚到的 finally 不会误清新请求的 in-flight（避免下一定时拍重叠作废新请求）。
  let lifecycleEpoch = 0
  let snapshotSeq = 0
  let tsSeq = 0
  let snapshotOwner: number | null = null
  let tsOwner: number | null = null
  // 单调度器拍计数（F3）：时序每 TS_POLL_TICKS 拍刷新一次；定时/可见性触发的刷新在途时
  // 跳过本轮（不重叠、不作废在途请求），慢请求完成后下一拍自然恢复
  let pollTicks = 0
  // 当前集群最新一次 cluster_overview 取数是否成功（fix1 必修3）：同簇刷新失败时 UI 允许
  // 保留旧 overview 展示（F4 语义），但 host 预算规划不得把它当 fresh 证据（回退 1000 上界）；
  // live 单独失败不牵连（overview 成功即 fresh）；切簇即重置，不跨集群继承。
  const overviewFresh = ref(false)
  // host 参数规划（F2）：反映最近一次时序加载的实际 (interval, topN) 与降级/超限状态
  const hostPlan = ref<HostParamsPlan | null>(null)

  /**
   * host 预算规划的 refCount 估计：当前集群快照 total（(tag,jobid) 配对数上界）。
   * overview 绑定当前集群（切换即重置），快照未就绪/partial（口径不完整）/最新取数失败
   * → 1000 保守上界（与后端授权配对上限同源）。
   */
  function hostRefEstimate(): number {
    const current = overview.value
    if (current === null || current.partial === true || !overviewFresh.value) return HOST_MAX_REFS
    return current.total
  }

  /** cluster_overview + running_jobs_live 一轮快照。返回是否有效落地：
   * false = 被 stop/切簇（epoch 前进）或更新请求作废，调用链必须终止。 */
  async function loadSnapshot(): Promise<boolean> {
    const myToken = ++snapshotSeq
    const myEpoch = lifecycleEpoch
    snapshotOwner = myToken
    snapshotLoading.value = true
    try {
      const [overviewResult, liveResult] = await Promise.allSettled([
        fetchClusterOverview(clusterName.value),
        fetchRunningJobsLive(clusterName.value),
      ])
      if (myToken !== snapshotSeq || myEpoch !== lifecycleEpoch) return false // 已作废
      const errors: string[] = []
      if (overviewResult.status === 'fulfilled') {
        overview.value = overviewResult.value
        overviewFresh.value = true // 当前集群最新取数成功（fresh 证据，独立于 live 成败）
      } else {
        errors.push(`集群总览加载失败: ${errorMessage(overviewResult.reason)}`)
        overviewFresh.value = false // 最新取数失败：预算规划回退保守上界（fix1 必修3）
      }
      if (liveResult.status === 'fulfilled') {
        liveJobs.value = liveResult.value
        liveLoaded.value = true
      } else errors.push(`实时作业加载失败: ${errorMessage(liveResult.reason)}`)
      snapshotError.value = errors.length > 0 ? errors.join('；') : null
      snapshotLoading.value = false
      return true
    } finally {
      // 仅当前 owner 释放 in-flight：被更新请求取代时不得误清新请求的标志（fix1 必修4）
      if (snapshotOwner === myToken) snapshotOwner = null
    }
  }

  /** 四个 (collector, group_by) 组合并发拉时序。返回是否有效落地（语义同 loadSnapshot）。
   * host 组合参数按当前集群规模规划（planHostParams，brief F2）：
   * 优先保 Top20 加粗 interval，仍超预算再减 topN；规划超限（>1000）不发送该请求，
   * 页面明示支持限制。none 组合恒用档位缺省粒度，不受 host 降级影响。 */
  async function loadTimeseries(): Promise<boolean> {
    const myToken = ++tsSeq
    const myEpoch = lifecycleEpoch
    tsOwner = myToken
    tsLoading.value = true
    const { windowMs, intervalMs, interval: defaultInterval } = RANGE_WINDOWS[timeseriesRange.value]
    const { from, to } = timeseriesWindow(timeseriesRange.value)
    const plan = planHostParams(windowMs, intervalMs, hostRefEstimate())
    hostPlan.value = plan
    try {
      const activeCombos = TS_REQUEST_COMBOS.filter(combo =>
        !(combo.groupBy === 'host' && plan.unsupported))
      const settled = await Promise.allSettled(
        activeCombos.map(({ collector, groupBy }) =>
          fetchClusterTimeseries({
            clusterName: clusterName.value,
            collector,
            groupBy,
            from,
            to,
            interval: groupBy === 'host' ? plan.interval : defaultInterval,
            topN: groupBy === 'host' ? plan.topN : undefined,
          })),
      )
      if (myToken !== tsSeq || myEpoch !== lifecycleEpoch) return false // 已作废
      const responses = new Map<string, ClusterTimeseries>()
      const failedCombos = new Set<string>()
      settled.forEach((result, i) => {
        const combo = activeCombos[i]
        if (result.status === 'fulfilled') {
          responses.set(`${combo.collector}|${combo.groupBy}`, result.value)
        } else {
          failedCombos.add(`${combo.collector}|${combo.groupBy}`)
        }
      })
      // unsupported 的 host 组合与失败组合同样保留同集群旧面板（可见降级提示），
      // 但属规划限制而非请求失败，不计入 tsError
      const retainedCombos = new Set(failedCombos)
      if (plan.unsupported) retainedCombos.add('cpumem|host')
      tsError.value = failedCombos.size === 0
        ? null
        : `时序加载失败（${failedCombos.size}/${activeCombos.length} 组合）`
      tsPanels.value = buildTsPanels(responses, tsPanels.value, retainedCombos)
      tsLoading.value = false
      return true
    } finally {
      // 仅当前 owner 释放 in-flight（fix1 必修4）：被更新请求取代时不得误清新请求的标志
      if (tsOwner === myToken) tsOwner = null
    }
  }

  /** 全量加载：先快照后时序——host 参数规划消费当前集群快照 total（快照失败时规划自动落到 1000 上界）。
   * 链守卫（fix1 必修1）：快照轮次被作废，或 await 间隙发生 stop/切簇（epoch 前进），
   * 链即终止——旧链不得在 stop/切簇后复活发出时序请求（也不得借当前 cluster 变量发出新簇请求）。 */
  async function loadAll(): Promise<void> {
    const epochBefore = lifecycleEpoch
    const snapshotApplied = await loadSnapshot()
    if (!snapshotApplied || lifecycleEpoch !== epochBefore) return
    await loadTimeseries()
  }

  /** 定时拍（30s 单调度器）：快照每拍、时序每 2 拍（60s）。
   * in-flight 约束：该类刷新在途时跳过本轮（不重叠、不递增代次），慢请求不被
   * 每拍作废造成饥饿；档位/集群切换走 watcher 的即时刷新（作废旧响应）不经过此处。 */
  function scheduledRefresh() {
    pollTicks += 1
    if (snapshotOwner === null) void loadSnapshot()
    if (pollTicks % TS_POLL_TICKS === 0 && tsOwner === null) void loadTimeseries()
  }

  function startPolling() {
    if (pollTimer !== null) return
    pollTimer = setInterval(() => {
      scheduledRefresh()
    }, POLL_INTERVAL_MS)
  }

  function stopPolling() {
    if (pollTimer !== null) {
      clearInterval(pollTimer)
      pollTimer = null
    }
  }

  /** 恢复可见立即全量加载（快照+时序，F3）；在途请求不重复发（同集群同参数，
   * 在途结果即将落地）。时序补拉后拍计数归零，下一次时序刷新仍是完整 60s 后。 */
  function resumeLoadAll() {
    if (snapshotOwner === null) void loadSnapshot()
    if (tsOwner === null) {
      void loadTimeseries()
      pollTicks = 0
    }
  }

  function handleVisibilityChange() {
    if (!started) return
    // node 环境无 document（单测），浏览器下页面隐藏暂停轮询、恢复立即补全量数据
    if (typeof document === 'undefined') return
    if (document.visibilityState === 'hidden') {
      stopPolling()
    } else {
      startPolling()
      resumeLoadAll()
    }
  }

  function start() {
    if (started) return
    started = true
    // 重启即全量首拉（含时序），拍计数归零：此后满 60s（两个完整拍）才周期重拉时序，
    // 不让上一轮生命周期的奇偶拍残留导致重启后 30s 就提前重拉（fix1 followup 重启节奏）
    pollTicks = 0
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
    lifecycleEpoch++ // 立即作废快照与时序的全部在途响应，loadAll 旧链随 epoch 检查终止（fix1 必修1）
    snapshotLoading.value = false
    tsLoading.value = false
  }

  watch(timeseriesRange, () => {
    if (started) void loadTimeseries()
  })
  watch(clusterName, () => {
    if (!started) return
    // 数据状态绑定当前集群（F4）：切换即重置，旧集群的快照/实时/面板/错误/规划
    // 一律不得展示或参与新集群的请求（host 规划不得拿上一集群 total 做预算）；
    // 仅同集群刷新失败允许保留旧数据（loadSnapshot/loadTimeseries 内部语义）
    overview.value = null
    liveJobs.value = []
    liveLoaded.value = false
    tsPanels.value = {}
    snapshotError.value = null
    tsError.value = null
    hostPlan.value = null
    overviewFresh.value = false // 旧集群取数证据不得跨集群继承（fix1 必修3）
    selectedGroupDimension.value = null // 维度选择是当前集群的 viewstate，切簇即清理（A→B→A 不残留）
    // 切簇立即推进上下文代次（fix1 必修2）：不等 B 快照完成即作废 A 的在途快照与时序，
    // A→B→A 的 ABA 亦被 epoch 单调性隔离
    lifecycleEpoch++
    void loadAll()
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
    hostPlan,
    // 组维度（Task2）：selected 是可写 viewstate（选择器回写），groupDimension 是生效值
    selectedGroupDimension,
    groupDimension,
    // 独立透出的快照错误（F4）：overview 失败而 live 成功等场景不被整页 fatal 独占，
    // 页面渲染非致命告警，不静默陈旧
    snapshotError,
    overviewPartial,
    loading,
    error,
    start,
    stop,
  }
}
