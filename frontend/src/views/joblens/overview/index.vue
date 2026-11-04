<template>
  <!--
    ClusterOverview - 集群总览页（方案 v4.1 Task 9）
    页面逻辑在 useOverviewPage（node env 可测的纯逻辑层），本文件只做模板装配与路由接线：
    顶栏（cluster 下拉 + 时序档位段选 + 「在作业列表中查看」跳转）→ JobStatsCards
    （overview.stats）→ GridStackPanel 只读默认布局（DEFAULT_OVERVIEW_DASHBOARD 单 tab）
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
      <!-- clustersReady 守卫：init 启动轮询前面板数据未开始加载，先渲染会闪现面板空态 -->
      <GridStackPanel
        v-if="clustersReady && panels.length > 0 && clusterName"
        class="overview-grid"
        :panels="panels"
        :editable="false"
      >
        <template
          v-for="panel in panels"
          :key="panel.id"
          #[`panel-${panel.id}`]
        >
          <OverviewPanelHost :panel="panel" :data="panelContext" :loading="loading" />
        </template>
      </GridStackPanel>
    </template>
  </div>
</template>

<script setup lang="ts">
/**
 * ClusterOverview - 集群总览页（方案 v4.1 Task 9）
 * 装配约定见文件头注释；页面逻辑（集群列表/默认选择/URL 同步/轮询启停/首拉失败兜底）
 * 全部在 useOverviewPage，本文件不写业务判断。
 * 时序组合失败为非致命：warning el-alert 呈现 tsError，不进首拉失败整页错误态。
 */
import { computed, onMounted, onUnmounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'

import GridStackPanel from '@/components/GridStackPanel.vue'
import JobStatsCards from '@/views/joblens/joblist/components/JobStatsCards.vue'

import type { TimeseriesRange } from './composables/useClusterOverview'
import { DEFAULT_OVERVIEW_DASHBOARD } from './composables/defaultOverviewDashboard'
import OverviewPanelHost from './components/OverviewPanelHost.vue'
import type { OverviewDataContext } from './components/panelDispatch'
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
  // URL 同步出口：replace 不产生历史记录（?cluster= 是视图状态而非导航）
  syncCluster: (cluster: string) => {
    void router.replace({ query: { ...route.query, cluster } })
  },
})

/** 默认布局面板（单 tab；多 tab 编辑器属后置清单，不渲染 tabs UI） */
const panels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0]?.panels ?? []

/** OverviewPanelHost 的 typed context（panelDispatch 契约：live 键名与 composable 不同） */
const panelContext = computed<OverviewDataContext>(() => ({
  overview: overview.value,
  live: liveJobs.value,
  liveLoaded: liveLoaded.value,
  ts: tsPanels.value,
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

/** 跳作业列表并带上当前集群（?cluster= 供列表页筛选沿用） */
function viewInJobList(): void {
  void router.push({ path: '/joblens', query: { cluster: clusterName.value } })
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
</style>
