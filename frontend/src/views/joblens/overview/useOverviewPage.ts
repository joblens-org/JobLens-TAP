/**
 * useOverviewPage - 集群总览页 setup 逻辑（方案 v4.1 Task 9）。
 *
 * 职责边界：页面数据轮询委托 useClusterOverview（Task 7），本层只做页面装配——
 * - cluster 下拉数据源：getClusters + 旧实现 string[] 兼容归一化（与 joblist fetchClusters 同语义）；
 * - 默认集群：URL 未带 ?cluster= 时选列表第一个并回写 URL；
 * - URL ?cluster= 同步：初始值由页面从 route.query 解析后注入，变更经 syncCluster 出口
 *   （页面用 router.replace 实现；composable 不直接依赖 vue-router，node env 可测）；
 * - 轮询接线：init（挂载）启动、dispose（卸载）提前释放——useClusterOverview 的
 *   onScopeDispose 自清理是兜底，显式 stop 仍是正确用法；
 * - 首拉失败整页兜底（评审钉死语义）：loading=false 且 liveLoaded=false 且 error 时
 *   firstLoadFailed=true，页面渲染错误态 + 重试，不放行 jobs 面板的「暂无运行中作业」
 *   假空态（panelDispatch 的 pending 分支只覆盖 loading 期间，首拉失败残窗归页面层）。
 */
import { computed, nextTick, onScopeDispose, ref, watch } from 'vue'

import { getClusters } from '@/api/jobs'
import type { ClusterInfo } from '@/api/types'

import { useClusterOverview } from './composables/useClusterOverview'

/**
 * 集群列表行归一：query_clusters 现行 wire 行（name 键）与旧实现 string[]/
 * 展示形状（cluster_name 键）→ 页面展示形状 ClusterInfo。
 * 输入按 unknown 逐行真实校验转换（非强转）：name/cluster_name 均非字符串的行丢弃，
 * display_name 缺失/非字符串回退 name；不靠类型断言制造不存在的 cluster_name。
 */
function toClusterInfo(row: unknown): ClusterInfo | null {
  if (typeof row === 'string') {
    return { cluster_name: row, display_name: row }
  }
  if (typeof row !== 'object' || row === null) return null
  const record = row as Record<string, unknown>
  const identity = typeof record.name === 'string'
    ? record.name
    : (typeof record.cluster_name === 'string' ? record.cluster_name : '')
  if (!identity) return null
  const displayName = typeof record.display_name === 'string' && record.display_name
    ? record.display_name
    : identity
  return { cluster_name: identity, display_name: displayName }
}

/** query_clusters 响应归一化：现行 {name,...} wire 行、旧实现 string[] 与展示形状均收敛为 ClusterInfo[] */
export function normalizeClusters(raw: unknown): ClusterInfo[] {
  if (!Array.isArray(raw)) return []
  return raw.map(toClusterInfo).filter((row): row is ClusterInfo => row !== null)
}

export interface OverviewPageOptions {
  /** URL ?cluster= 初始值（页面从 route.query 解析后注入；缺省空串 = 无预选） */
  initialCluster?: string
  /** 集群列表数据源（默认 getClusters；响应形态由 normalizeClusters 兜底） */
  loadClusters?: () => Promise<unknown>
  /** cluster 变更的 URL 同步出口（页面用 router.replace 实现；测试注入 spy） */
  syncCluster?: (cluster: string) => void
  /**
   * route.query.cluster 回读源（页面传入 getter，须读响应式状态如 computed ref）。
   * task-5：同页 query 变化（pushState/popstate、浏览器前进/后退）数据跟随当前
   * query——与"selectCluster 回写 URL"对称的只读入口，命中同值时静默跳过（一致性
   * 守卫，防 replace 自激重复拉取）。缺省不启用（node 单测无路由）。
   */
  routeCluster?: () => string
}

export function useOverviewPage(options: OverviewPageOptions = {}) {
  const loadClusters = options.loadClusters ?? getClusters
  const syncCluster = options.syncCluster

  const clusters = ref<ClusterInfo[]>([])
  const clustersError = ref<string | null>(null)
  // 集群列表至少完成一次加载（成功或失败）：区分"加载中"与"加载完但为空"，
  // 避免初始化在途时闪现「暂无可用集群」假空态
  const clustersReady = ref(false)
  const clusterName = ref(options.initialCluster ?? '')

  const data = useClusterOverview(clusterName)

  /**
   * 页面实例生命周期标记（F5）：显式 dispose 与宿主作用域释放（组件卸载）都置位，
   * 使 init/retry 在 await 间隙（集群列表/nextTick）恢复后的一切 continuation——
   * 默认选择、URL 回写、轮询启动——永久失效。useClusterOverview 的 onScopeDispose
   * 只能停止「已有」轮询，拦不住仍在飞的 init continuation 里未来的 start；
   * 作用域销毁后再 start 会把轮询/监听泄漏到作用域之外，必须由本标记拦截。
   */
  let disposed = false
  function markDisposed(): void {
    if (disposed) return // dispose 幂等
    disposed = true
    data.stop()
  }
  // failSilently：无活动 effect scope 的单测直接调用不告警；页面卸载时由 Vue 触发
  onScopeDispose(markDisposed, true)

  /**
   * 首拉失败（评审钉死语义，逐字对齐派发令：loading=false 且 liveLoaded=false 且 error）。
   * 覆盖两种首拉残窗：全部端点失败（overview=null 全空），以及 overview 成功但 live 失败
   * （jobs 面板在 loading=false 后不再进骨架，会裸露「暂无运行中作业」假空态）。
   * 成功后的瞬时轮询失败 liveLoaded 已置 true（旧数据仍真实），不触发整页错误态。
   */
  const firstLoadFailed = computed(() =>
    !data.loading.value && !data.liveLoaded.value && data.error.value !== null)

  async function loadClusterList(): Promise<void> {
    clustersError.value = null
    try {
      clusters.value = normalizeClusters(await loadClusters())
    } catch (reason) {
      clustersError.value = reason instanceof Error ? reason.message : String(reason)
    } finally {
      clustersReady.value = true
    }
  }

  /** cluster 下拉选择：更新数据源集群并回写 URL（唯一回写入口） */
  function selectCluster(name: string): void {
    clusterName.value = name
    syncCluster?.(name)
  }

  /**
   * route query 回读入口（task-5）：URL 已是事实来源，只更新数据源集群、不回写 URL
   * （与 selectCluster 的唯一回写出口对称）。同值守卫是 selectCluster 回写的自激防护：
   * router.replace 落地触发 query 变化时 clusterName 已是新值，静默跳过不重复拉取。
   */
  function applyClusterFromRoute(name: string): void {
    if (!name || name === clusterName.value) return
    clusterName.value = name
  }

  // query-only 导航 / popstate（浏览器前进后退）：数据跟随当前 query（task-5 A02 语义纠正）
  if (options.routeCluster) {
    watch(options.routeCluster, (next) => {
      applyClusterFromRoute(next)
    })
  }

  /** 页面初始化：拉集群列表 → URL 无集群时默认选第一个（回写 URL）→ 有集群即启动轮询。
   * 每个 await 恢复后先查卸载标记（F5）：等待期间卸载则本次实例 continuation 永久失效 */
  async function init(): Promise<void> {
    await loadClusterList()
    if (disposed) return
    if (!clusterName.value && clusters.value.length > 0) {
      selectCluster(clusters.value[0].cluster_name)
      // 让 watch(clusterName) 在 started=false 时先排空（其回调对未启动是 no-op）：
      // 若不等待，watcher 在 start() 的 loadAll 之后才运行，会再发一轮全量重复首拉
      // （每次冷访问 12 请求而非 6，含 ES 聚合），retry 恢复路径同理。
      await nextTick()
      if (disposed) return
    }
    // URL 带集群但列表失败时数据照常启动（下拉不可用但页面可用）
    if (clusterName.value) data.start()
  }

  /** 重试入口：集群列表重拉；已选集群时先 stop 再 start（强制重拉全部数据）。已卸载实例 no-op */
  async function retry(): Promise<void> {
    if (disposed) return
    if (clusterName.value) data.stop()
    await init()
  }

  /** 提前释放（页面 onUnmounted 接线；宿主作用域释放同样触发标记，见 onScopeDispose） */
  function dispose(): void {
    markDisposed()
  }

  return {
    clusters,
    clustersError,
    clustersReady,
    clusterName,
    selectCluster,
    overview: data.overview,
    liveJobs: data.liveJobs,
    liveLoaded: data.liveLoaded,
    tsPanels: data.tsPanels,
    timeseriesRange: data.timeseriesRange,
    // 组维度（Task2）：selected 是可写 viewstate（面板选择器回写），groupDimension 是生效值
    selectedGroupDimension: data.selectedGroupDimension,
    groupDimension: data.groupDimension,
    // host 参数规划（F2）：页面按 degraded/unsupported 渲染降级或支持限制告警
    hostPlan: data.hostPlan,
    // 非致命快照错误与 partial 口径信号（F4）：页面渲染告警条，不进整页错误态
    snapshotError: data.snapshotError,
    overviewPartial: data.overviewPartial,
    // 非致命时序失败信号：页面渲染 warning 警告条（不进 firstLoadFailed 整页错误态）
    tsError: data.tsError,
    loading: data.loading,
    error: data.error,
    firstLoadFailed,
    init,
    retry,
    dispose,
  }
}
