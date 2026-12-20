<template>
  <!--
    ClusterOverview - 集群总览页（方案 v4.1 Task 9；task-5 响应式与语义容器修复）
    页面逻辑在 useOverviewPage（node env 可测的纯逻辑层），本文件只做模板装配与路由接线：
    顶栏（cluster 下拉 + 时序档位段选 + 「在作业列表中查看」跳转）→ JobStatsCards
    （overview.stats）→ overview 局部只读 CSS 网格（DEFAULT_OVERVIEW_DASHBOARD 单 tab，
    w→span、数组序→阅读序；不用全站 GridStack 显示，jobtype/表格高度由内容决定）
    + OverviewPanelHost 分发。首拉失败整页错误态 + 重试（评审钉死：不放行 jobs 面板
    「暂无运行中作业」假空态）。
  -->
  <div class="cluster-overview">
    <!-- 顶栏：标题 + 集群下拉 + 时序档位 + 跳作业列表 -->
    <section class="overview-toolbar">
      <div class="overview-toolbar-copy">
        <p class="eyebrow">JobLens Cluster Overview</p>
        <h1 class="overview-title">集群总览</h1>
        <p class="overview-subtitle">{{ selectedClusterLabel }} · 每 30 秒自动刷新</p>
      </div>
      <div class="overview-toolbar-actions">
        <el-select
          class="cluster-select"
          :model-value="clusterName"
          placeholder="选择集群"
          filterable
          @change="selectCluster"
        >
          <el-option
            v-for="cluster in clusters"
            :key="cluster.cluster_name"
            :label="cluster.display_name || cluster.cluster_name"
            :value="cluster.cluster_name"
          />
        </el-select>
        <el-segmented v-model="timeseriesRange" :options="rangeOptions" />
        <el-button @click="viewInJobList">在作业列表中查看</el-button>
      </div>
    </section>

    <!-- 首拉失败兜底（最高优先级）：错误提示 + 重试入口，不放行 jobs 面板假空态 -->
    <div v-if="firstLoadFailed" class="overview-fatal">
      <el-empty :description="error ?? '首次加载失败'">
        <el-button type="primary" :loading="loading" @click="retry">重试</el-button>
      </el-empty>
    </div>

    <template v-else>
      <!-- 集群列表加载失败且无备选：无法选择集群，提示 + 重试；URL 带集群时数据仍可加载 -->
      <el-alert
        v-if="clustersReady && clustersError !== null && clusters.length === 0"
        :title="`集群列表加载失败: ${clustersError}`"
        type="error"
        :closable="false"
        show-icon
      >
        <el-button size="small" @click="retry">重试</el-button>
      </el-alert>
      <!-- 列表加载完成但为空：无集群可看，数据轮询未启动 -->
      <el-empty
        v-else-if="clustersReady && clusters.length === 0"
        description="暂无可用集群"
      />
      <!-- 时序组合失败（非致命）：警告条提示，失败组合面板保留旧数据；统计卡与面板照常渲染 -->
      <el-alert
        v-if="clustersReady && tsError !== null"
        :title="tsError"
        type="warning"
        :closable="false"
        show-icon
      />
      <!-- 快照 partial 口径（非致命，持续告警）：部分来源失败/截断，统计与分布按不完整口径呈现，
           恢复完整快照后自动解除 -->
      <el-alert
        v-if="clustersReady && overviewPartial"
        title="数据不完整：部分调度器来源失败或被截断，以下统计与分布为部分口径"
        type="warning"
        :closable="false"
        show-icon
      />
      <!-- 快照加载失败（非致命，F4）：overview 失败而 live 成功等场景错误可见，不静默陈旧 -->
      <el-alert
        v-if="clustersReady && !firstLoadFailed && snapshotError !== null"
        :title="snapshotError"
        type="warning"
        :closable="false"
        show-icon
      />
      <!-- host 预算降级/超限（非致命，文字自明）：规划恢复非降级后告警随之消失 -->
      <el-alert
        v-if="clustersReady && (hostPlan?.degraded || hostPlan?.unsupported)"
        :title="hostPlanNotice"
        type="warning"
        :closable="false"
        show-icon
      />
      <JobStatsCards v-if="overview" :stats="overview.stats" />
      <!-- clustersReady 守卫：init 启动轮询前面板数据未开始加载，先渲染会闪现面板空态。
           overview 局部只读网格：panel.grid.w 驱动 span（12 通栏/6 半幅两列），
           数组顺序即 DOM 顺序即阅读顺序；data-panel-id/gs-id 语义标记供验收定位 -->
      <div
        v-if="clustersReady && panels.length > 0 && clusterName"
        class="overview-grid"
      >
        <section
          v-for="panel in panels"
          :key="panel.id"
          class="overview-panel"
          :class="{ 'overview-panel--chart': isChartPanel(panel), 'overview-panel--group': isGroupDimensionPanel(panel) }"
          :data-panel-id="panel.id"
          :gs-id="panel.id"
          :aria-label="panel.title"
          :style="{ gridColumn: `span ${panel.grid.w}` }"
        >
          <OverviewPanelHost
            :panel="panel"
            :data="panelContext"
            :loading="loading"
            @select-dimension="onSelectDimension"
            @view-jobs="viewInJobList"
          />
        </section>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
/**
 * ClusterOverview - 集群总览页（方案 v4.1 Task 9；task-5 响应式与语义容器修复）
 * 装配约定见文件头注释；页面逻辑（集群列表/默认选择/URL 同步/轮询启停/首拉失败兜底）
 * 全部在 useOverviewPage，本文件不写业务判断。
 * 时序组合失败为非致命：warning el-alert 呈现 tsError，不进首拉失败整页错误态。
 * URL ?cluster= 双向：初始值 + 下拉回写（router.replace），同页 query 变化/前进后退
 * 经 routeCluster 回读源跟随当前 query（一致性守卫在 useOverviewPage）。
 */
import { computed, onMounted, onUnmounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import JobStatsCards from '@/views/joblens/joblist/components/JobStatsCards.vue'
import type { GroupDimensionId, PanelConfig } from '@/api/joblens'

import type { TimeseriesRange } from './composables/useClusterOverview'
import { DEFAULT_OVERVIEW_DASHBOARD } from './composables/defaultOverviewDashboard'
import OverviewPanelHost from './components/OverviewPanelHost.vue'
import { isGroupDimensionPanel, type OverviewDataContext } from './components/panelDispatch'
import { useOverviewPage } from './useOverviewPage'

const route = useRoute()
const router = useRouter()

// route.query.cluster 类型为 string | (string|null)[] | null，取首值
const queryCluster = route.query.cluster
const initialCluster = typeof queryCluster === 'string'
  ? queryCluster
  : Array.isArray(queryCluster)
    ? (queryCluster[0] ?? '')
    : ''

/** route.query.cluster 响应式只读源：同页 query 变化 / popstate 时数据跟随当前 query */
const routeCluster = computed(() => {
  const query = route.query.cluster
  if (typeof query === 'string') return query
  if (Array.isArray(query)) return query[0] ?? ''
  return ''
})

const {
  clusters,
  clustersError,
  clustersReady,
  clusterName,
  selectCluster,
  overview,
  liveJobs,
  liveLoaded,
  tsPanels,
  timeseriesRange,
  selectedGroupDimension,
  groupDimension,
  tsError,
  hostPlan,
  snapshotError,
  overviewPartial,
  loading,
  error,
  firstLoadFailed,
  init,
  retry,
  dispose,
} = useOverviewPage({
  initialCluster,
  // route 回读源（task-5）：query-only 导航/前进后退数据跟随当前 query，不回写 URL
  routeCluster: () => routeCluster.value,
  // URL 同步出口：replace 不产生历史记录（?cluster= 是视图状态而非导航）
  syncCluster: (cluster: string) => {
    void router.replace({ query: { ...route.query, cluster } })
  },
})

/** 默认布局面板（单 tab；多 tab 编辑器属后置清单，不渲染 tabs UI） */
const panels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0]?.panels ?? []

/**
 * 图表面板（折线/分布）使用固定高度带宽（含标题）；jobtype 卡与作业表高度由内容
 * 决定（表格内部有界滚动），消除固定预留空白（task-5 紧凑布局语义）。
 */
function isChartPanel(panel: PanelConfig): boolean {
  return panel.type === 'line' || panel.type === 'distribution'
}

/**
 * OverviewPanelHost 的 typed context（panelDispatch 契约：live 键名与 composable 不同）。
 * Task2：groupDimension 为当前生效组维度（图表/表格共用），hasCluster 供作业列表
 * 入口在未选集群时禁用。
 */
const panelContext = computed<OverviewDataContext>(() => ({
  overview: overview.value,
  live: liveJobs.value,
  liveLoaded: liveLoaded.value,
  ts: tsPanels.value,
  groupDimension: groupDimension.value,
  hasCluster: clusterName.value !== '',
  clusterName: clusterName.value,
}))

/** 时序档位段选选项（值域与 TimeseriesRange 对齐，档位映射在 useClusterOverview） */
const rangeOptions: Array<{ label: string; value: TimeseriesRange }> = [
  { label: '近 1 小时', value: '1h' },
  { label: '近 6 小时', value: '6h' },
  { label: '近 24 小时', value: '24h' },
]

/**
 * host 参数规划告警文案（F2）：降级时明示实际聚合粒度/TopN 及规模依据；
 * 超限（估计 >1000）明示服务端授权配对上限。文字自明语义，不靠颜色表达。
 */
const hostPlanNotice = computed(() => {
  const plan = hostPlan.value
  if (!plan) return ''
  if (plan.unsupported) {
    return `主机维度时序已停用：集群作业数 ${plan.refEstimate} 超过服务端授权配对上限 1000`
  }
  return `主机时序已适配集群规模：聚合粒度 ${plan.interval}、Top ${plan.topN}（按 ${plan.refEstimate} 条作业的桶预算规划）`
})

const selectedClusterLabel = computed(() => {
  const current = clusters.value.find(item => item.cluster_name === clusterName.value)
  return current ? (current.display_name || current.cluster_name) : (clusterName.value || '未选择集群')
})

/** 跳作业列表并带上当前集群（?cluster= 供列表页筛选沿用，首个列表请求即用该集群） */
function viewInJobList(): void {
  void router.push({ path: '/joblens', query: { cluster: clusterName.value } })
}

/** 面板维度选择回写（Task2）：纯客户端 viewstate，不触发任何新请求 */
function onSelectDimension(dimension: GroupDimensionId): void {
  selectedGroupDimension.value = dimension
}

onMounted(() => {
  void init()
})

onUnmounted(() => {
  // 显式提前释放；useClusterOverview 的 onScopeDispose 自清理是兜底而非替代
  dispose()
})
</script>

<style scoped>
.cluster-overview {
  padding: var(--spacing-lg);
}

/* ---- 顶栏 ----
   标题区与操作区两端对齐，窄屏换行 */
.overview-toolbar {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: var(--spacing-md);
  flex-wrap: wrap;
  margin-bottom: var(--spacing-lg);
}

.overview-toolbar-copy {
  min-width: 0;
}

.eyebrow {
  margin: 0 0 var(--spacing-xs);
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
  font-weight: 600;
  letter-spacing: 0.06em;
  text-transform: uppercase;
}

.overview-title {
  margin: 0;
  font-size: var(--font-size-lg);
  font-weight: 600;
  color: var(--text-color-primary);
  line-height: 1.3;
}

.overview-subtitle {
  margin: var(--spacing-xs) 0 0;
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
}

.overview-toolbar-actions {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  flex-wrap: wrap;
}

.cluster-select {
  min-width: 180px;
}

/* ---- 首拉失败整页兜底 ---- */
.overview-fatal {
  padding: 64px 0;
}

/* ---- 面板只读网格（overview 局部模式，task-5）----
   不复用全站 GridStack 显示：总览是纯只读默认布局，CSS Grid 即可表达 panelconfig
   （grid.w → span、数组序 → 阅读序），并让 jobtype/表格高度由内容决定，消除桌面
   固定 y/h 预留的数百像素空白。panelId 语义标记（data-panel-id/gs-id）保留，
   验收/回归定位不依赖布局库；editor/详情页共享 GridStack 行为不受影响。 */
.overview-grid {
  display: grid;
  grid-template-columns: repeat(12, minmax(0, 1fr));
  gap: 8px;
}

.overview-panel {
  min-width: 0;
}

/* 图表面板（折线/分布）：固定高度带宽（含 ChartCard 标题）；半幅 ~600px 两列可读 */
.overview-panel--chart {
  height: 320px;
}

/* ---- 组维度卡高度分配（fix2 F5）----
   320px 固定带宽为名义值：header 换行（自适应头）与计数说明行需要更多高度时，
   组卡按内容自适应增长（min-height 320 保持名义带宽），图表可读下限 200px
   优先于固定带宽——否则共享 EchartsLine 的 min-height 200 会撑出 flex 分配区、
   canvas 覆盖说明行。仅组卡生效；其他图表面板与其余布局不受影响。 */
.overview-panel--group.overview-panel--chart {
  height: auto;
  min-height: 320px;
}

/* ---- 移动端（≤768px）单列全宽（overview 局部断点）----
   跨度还原为整行（!important 覆盖行内 span），DOM 顺序即堆叠顺序；图表保持 320px
   高（≥240 可读下限），jobtype/表格仍由内容决定高度，无桌面 y 坐标残留空位。 */
@media (max-width: 768px) {
  .overview-panel {
    grid-column: 1 / -1 !important;
  }
}

</style>
