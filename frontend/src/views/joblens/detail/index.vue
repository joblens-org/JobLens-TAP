<template>
  <!--
    JobDetail - 作业详情页
    展示单个作业的监控数据,由 DashboardConfig 驱动渲染
  -->
  <div ref="dashboardElement" class="dashboard-container" v-loading="fullscreenLoading" element-loading-text="Loading..."
    element-loading-background="rgba(255, 255, 255, 0.7)">
    <el-alert v-if="observeOnly" data-testid="observe-only-banner" title="只读查看：不会启动采集，也不会添加监控历史。" type="info" :closable="false" show-icon />
    <!-- 头部控制栏 -->
    <DetailHeaderControls
      :model-value="pickerRange"
      :auto-refresh="automatic"
      :jobId="jobInfo.jobId"
      :currentTime="currentTime"
      :isAdmin="isAdmin"
      :observe-only="observeOnly"
      @change="handleTimeRangeChange"
      @editing="pause"
      @auto-refresh-change="handleAutoRefreshChange"
      @full-range="handleFullRange"
      @share-click="shareDialogVisible = true"
      @debug-click="openDebug"
    />

    <!-- 详情页只读渲染:JobInfoPanel + 多标签看板 -->
    <JobInfoPanel v-if="!invalidJob && !jobNotFound && !loadError" :jobInfo="jobInfo" />

    <!-- 多标签看板:遍历 dashboardConfig.tabs,每个 tab 渲染自己的 DashboardView -->
    <el-tabs
      v-if="!invalidJob && !jobNotFound && !loadError"
      v-model="activeTabId"
      type="border-card"
      class="detail-tabs"
      @tab-change="handleTabChange"
    >
      <el-tab-pane
        v-for="tab in dashboardConfig.tabs"
        :key="tab.id"
        :label="tab.label"
        :name="tab.id"
      >
        <DashboardView :monitorData="chartData" :panels="tab.panels" :active="tab.id === activeTabId" :chart-errors="chartErrors" :loading="streamLoading" />
      </el-tab-pane>
    </el-tabs>

    <!-- 非法作业 ID 空状态（仅 URL 中的 jobid 格式非法） -->
    <div v-if="invalidJob && !jobNotFound && !loadError" class="invalid-job-container">
      <el-empty description="Invalid job ID. Please open the detail page from the job list.">
        <el-button type="primary" @click="goBackToList">Back to Job List</el-button>
      </el-empty>
    </div>

    <!-- 作业不存在或不可见（J01）：保留后端 msg，不再误报为非法 ID -->
    <div v-if="jobNotFound && !loadError" class="invalid-job-container">
      <el-empty :description="notFoundMessage">
        <el-button type="primary" @click="goBackToList">Back to Job List</el-button>
        <el-button @click="retryLoad">Retry</el-button>
      </el-empty>
    </div>

    <!-- 数据加载失败状态（J07/500/未知）:提供重试入口,避免白屏 -->
    <div v-if="loadError" class="invalid-job-container">
      <el-empty :description="loadErrorMessage">
        <el-button type="primary" @click="retryLoad">Retry</el-button>
      </el-empty>
    </div>

    <!-- 分享弹窗:生成极简可复制文本(数据链接 + 文档链接) -->
    <ShareDialog
      v-model="shareDialogVisible"
      :clusterName="clusterName"
      :jobId="jobInfo.jobId"
      :userGroups="routeGroups()"
    />
  </div>
</template>

<script setup lang="ts">
import { ref, reactive, nextTick, onMounted, onUnmounted, provide } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElButton } from 'element-plus'
import DetailHeaderControls from './components/DetailHeaderControls.vue'
import JobInfoPanel from './components/JobInfoPanel.vue'
import DashboardView from './components/DashboardView.vue'
import ShareDialog from './components/ShareDialog.vue'
import {
  joblensJobOpt,
  jobIsExist,
  getJobIsMonitored,
  addMonitoredJobToHis,
} from '@/api/joblens'
import type {
  JobIsMonitoredData,
  JobOptData,
  MonitorRecordData,
  JobExistData,
} from '@/api/joblens'
import {
  withTimezone,
  parseServerTime,
  toISOWithTZ,
} from '@/domain/datetime'
import { useClock } from './composables/useClock'
import { useDashboardConfig } from './composables/useDashboardConfig'
import { showError, showBusinessError, extractErrorMessage, getFriendlyStatusMessage } from '@/utils/errors'
import { createIntervalGate } from '@/utils/intervalGate'
import { useDetailStream } from './composables/useDetailStream'
import { useAuth } from '@/composables/useAuth'
import { pointBudget } from '@/domain/detailEntities'
import { buildChartRequests, type ChartPanelSpec } from '@/domain/detailCharts'
import { detailTimeRangeKey, detailTimeSelectKey, jobMonitorRange, type DetailTimeRange } from '@/domain/detailTime'
import { useDetailTime } from './composables/useDetailTime'

// ---- 类型定义 ----
/** 作业信息 */
interface JobInfo {
  owner: string
  jobId: string | number | null
  status: string
  startTime: string | null
  runtime: string | null
  monitoringTime: number | null
  nodeIp: string
  observedStart: string | null
  observedHosts: string[]
}


// ---- URL 参数 ----
const route = useRoute()
const router = useRouter()
const { isAdmin } = useAuth()
const jobId = (route.query.jobid as string) || ''
const tgtUsername = (route.query.target_username as string) || (route.query.tgt_username as string) || ''
const clusterName = (route.query.cluster_name as string) || ''
const observeOnly = route.query.observe_only === '1'

// ---- 响应式状态 ----
const fullscreenLoading = ref(false)
const hasAddedToHistory = ref(false)
const autoCollectTriggered = ref(false)
/** 分享弹窗可见性 */
const shareDialogVisible = ref(false)

/** 非法作业 ID（仅 URL 中 jobid 格式非法），展示空状态而非空白页 */
const invalidJob = ref(false)
/** 作业确认不存在/不可见（J01），与格式非法、加载失败分开提示 */
const jobNotFound = ref(false)
const notFoundMessage = ref('Job not found or no longer visible.')
/** 数据加载失败标记（J07/500/网络异常），展示错误空态与重试按钮 */
const loadError = ref(false)
const loadErrorMessage = ref('Failed to load job data. Please check the network or backend service.')

// 作业信息
const jobInfo = reactive<JobInfo>({
  owner: '',
  jobId: null,
  status: '',
  startTime: null,
  runtime: null,
  monitoringTime: null,
  nodeIp: '',
  observedStart: null,
  observedHosts: [],
})

// 时钟 + 作业运行时长（composable 自管定时器与清理）
const { currentTime, startClock, startJobRuntimeClock } = useClock(jobInfo)

// 附属信息降频闸门：监控时长是慢变量 60s 一次；作业状态 30s 一次（STOP 自动暂停最多延迟一个周期）
const monitorTimeGate = createIntervalGate(60_000)
const jobStatusGate = createIntervalGate(30_000)

// 监控数据(各 job_* 键的数据段,由 parseMonitorResponse 合并)
const { chartData, chartErrors, loading: streamLoading, load: loadStream, clear: clearStream, cancel: cancelStream } = useDetailStream()
const { automatic, range: selectedTimeRange, pickerRange, pause, resume, select, initialize, startPolling, setMonitorSpan, armFullRange, applyAutoSpan } = useDetailTime(
  async () => {
    // 自动刷新轮询走增量：只补查缺口与回查跨度，而非整窗重查（BLOCKER-2）。
    // 首载/时间范围变化/作业身份变化仍走整窗（见其余 fetchMonitorData 调用点）。
    await Promise.all([
      fetchMonitorData(jobInfo.jobId, false, { isAutoRefresh: true }),
      ...(monitorTimeGate.due() ? [refreshMonitorInfo()] : []),
      ...(jobStatusGate.due() ? [refreshJobStatus()] : []),
    ])
  },
  cancelStream,
  () => jobInfo.status,
)
provide(detailTimeRangeKey, selectedTimeRange)
provide(detailTimeSelectKey, handleChartRangeSelect)
const dashboardElement = ref<HTMLElement | null>(null)
const rawMode = ref(false)

// Dashboard 配置 + 轮询 section 反推（composable 管理加载与 activeTabId 重置）
const { dashboardConfig, activeTabId, loadDashboardConfig, getPollSections, getActiveTabOutputSections } = useDashboardConfig()

// 内部状态
const heJobRealGroup = ref((route.query.real_group as string) || '')
const routeGroups = () => heJobRealGroup.value.split(',').map(group => group.trim()).filter(Boolean)


// ============================================================
// 工具函数
// ============================================================

/** 当前 tab 最小面板宽度缓存：宽度只随布局变化，避免每轮轮询强制同步布局（reflow）。 */
let cachedPanelWidth: number | null = null

function activeTabPanelWidth(): number {
  if (cachedPanelWidth !== null) return cachedPanelWidth
  const widths = [...(dashboardElement.value?.querySelectorAll('.el-tab-pane:not([style*="display: none"]) .grid-stack-item') ?? [])]
    .map(element => element.getBoundingClientRect().width)
    .filter(width => width > 0)
  cachedPanelWidth = widths.length ? Math.min(...widths) : dashboardElement.value?.clientWidth ?? 2
  return cachedPanelWidth
}

function invalidatePanelWidth(): void {
  cachedPanelWidth = null
}

// ============================================================
// 应用作业信息
// ============================================================

function applyJobInfo(detail: any) {
  // 防御：后端返回缺 jobInfo 字段（data 为空数组等）时直接忽略，由调用方决定后续处理
  if (!detail || typeof detail !== 'object') return
  jobInfo.owner = detail.owner || ''
  jobInfo.jobId = detail.jobId || null
  jobInfo.status = detail.jobStatus || ''
  jobInfo.startTime = detail.jobStartTime || null
  const nodeList = detail.JobNodeList || ''
  const parts = nodeList.split('@')
  jobInfo.nodeIp = parts.length > 1 ? parts.pop()! : parts[0] || ''
  jobInfo.monitoringTime = detail.monitoringTime ?? null
  heJobRealGroup.value = detail.HepJob_RealGroup || heJobRealGroup.value
}

// ============================================================
// 监控数据获取
// ============================================================

/**
 * 获取监控数据：把当前 tab 的面板组装为 v2 图级请求（useDetailStream 文档化的形状）。
 * 同一 output 的多个面板折叠为一张图；合并完全由 composable 负责，页面不再自行合并。
 */
async function fetchMonitorData(
  jobid: string | number | null,
  _skipRetry = false,
  options: {
    _isFullRefresh?: boolean
    sections?: string[]
    since?: string
    isAutoRefresh?: boolean
  } = {}
): Promise<void> {
  if (!jobid) return
  const tab = dashboardConfig.value.tabs.find(candidate => candidate.id === activeTabId.value)
  const outputSections = getActiveTabOutputSections()
  const panels: ChartPanelSpec[] = (tab?.panels ?? []).flatMap(panel => {
    const section = outputSections[panel.metric.output]
    if (!section) return []
    return [{ id: panel.id, output: panel.metric.output, section, options: panel.options }]
  })
  if (!panels.length) { cancelStream(); return }
  await nextTick()
  const budget = pointBudget(activeTabPanelWidth())
  const range = selectedTimeRange.value.map(value => new Date(value).toISOString())
  const { charts } = buildChartRequests({
    panels, from: range[0], to: range[1], targetPoints: budget,
    mode: rawMode.value ? 'raw' : 'auto',
  })
  await loadStream({
    jobId: String(jobid), cluster_name: clusterName,
    start_time: withTimezone(range[0]), end_time: withTimezone(range[1]),
    sections: getPollSections(), charts,
    ...(tgtUsername ? { target_username: tgtUsername } : {}),
    ...(heJobRealGroup.value ? { user_groups: routeGroups() } : {}),
  }, options.isAutoRefresh === true)
}


/**
 * 刷新监控时长与首末样本时间（同一接口一次请求）：
 * 时长写入 jobInfo；归一化后的固定窗口写入 useDetailTime（全范围与 STOP 自适应共用）；
 * 无数据或失败返回 null，调用方静默回退。
 */
async function refreshMonitorInfo(jobid: string | number | null = jobInfo.jobId) {
  if (jobid == null) return null
  const data: JobIsMonitoredData = {
    jobId: String(jobid),
    cluster_name: clusterName,
    ...(tgtUsername ? { target_username: tgtUsername } : {}),
  }
  if (heJobRealGroup.value) {
    data.user_groups = routeGroups()
  }
  try {
    const res = await getJobIsMonitored(data)
    if (res.status === '200') {
      jobInfo.monitoringTime = res.data?.time_diff ?? null
      if (jobInfo.status === 'STOP') {
        jobInfo.observedStart = res.data?.first_seen ?? null
        jobInfo.observedHosts = res.data?.observed_hosts ?? []
      }
      const span = jobMonitorRange(res.data?.first_seen, res.data?.last_seen)
      setMonitorSpan(span)
      return { span, monitored: res.data?.is_monitoring === true }
    }
  } catch {
    // 静默处理
  }
  return null
}

/**
 * STOP 作业自适应：查询监控首末样本时间并切换窗口到全量固定范围，随后整窗重查一次。
 * 用户手动选择过窗口、无监控数据或查询失败时返回 false，由调用方回退原实时窗口逻辑。
 */
async function adaptStopRange(): Promise<boolean> {
  const info = await refreshMonitorInfo()
  if (!info?.span || !applyAutoSpan()) return false
  clearStream()
  await fetchMonitorData(jobInfo.jobId, false)
  return true
}

/** 时间选择栏“Full range”：一键切到作业全范围（RUNNING 右界随轮询推进，STOP 到监控末点）。 */
async function handleFullRange(): Promise<void> {
  if (!jobInfo.jobId) return
  if (!armFullRange()) {
    const info = await refreshMonitorInfo()
    if (!info?.span || !armFullRange()) return
  }
  clearStream()
  await fetchMonitorData(jobInfo.jobId, false)
}

/** 添加作业到历史记录 */
function addJobToHistory() {
  if (observeOnly) return
  if (hasAddedToHistory.value) return
  hasAddedToHistory.value = true

  const completeJobInfo: Record<string, unknown> = { ...jobInfo }
  completeJobInfo.monitorStartTime = new Date()
    .toLocaleString('en-US', {
      timeZone: 'Asia/Shanghai',
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    })
    .replace(/\//g, '-')
  completeJobInfo.HepJob_RealGroup = heJobRealGroup.value

  const data: MonitorRecordData = {
    jobInfo: completeJobInfo,
    cluster_name: clusterName,
    tgt_username: tgtUsername,
  }
  if (heJobRealGroup.value) {
    data.user_groups = routeGroups()
  }

  fullscreenLoading.value = true
  addMonitoredJobToHis(data)
    .then((res) => {
      fullscreenLoading.value = false
      if (res.status === '200') {
        // 成功
      } else {
        showBusinessError(res.status, res.msg, 'Unknown error')
      }
    })
    .catch((error) => {
      fullscreenLoading.value = false
      showError(error, 'Internal Error')
    })
}

// ============================================================
// 作业数据加载
// ============================================================

async function refreshJobStatus(): Promise<void> {
  if (!jobInfo.jobId || jobInfo.status === 'STOP') return
  try {
    const response = await jobIsExist({
      jobId: String(jobInfo.jobId), cluster_name: clusterName,
      target_username: tgtUsername,
      ...(heJobRealGroup.value ? { user_groups: routeGroups() } : {}),
    })
    if (response.status === 'J05') {
      jobInfo.status = 'STOP'
    } else if (response.status === '200') {
      const detail: unknown = Array.isArray(response.data) ? response.data[0] : response.data
      if (detail && typeof detail === 'object' && 'jobStatus' in detail && typeof detail.jobStatus === 'string') {
        jobInfo.status = detail.jobStatus
      }
    }
    if (jobInfo.status === 'STOP') await adaptStopRange()
  } catch (error) {
    showError(error, 'Failed to refresh job status')
  }
}

/** 打开页面时自动触发采集：仅 RUNNING 且尚未在监控中的作业，每次加载只触发一次。 */
async function ensureCollection(): Promise<void> {
  if (observeOnly) return
  if (autoCollectTriggered.value || jobInfo.status !== 'RUNNING' || !jobInfo.jobId) return
  autoCollectTriggered.value = true
  const groups = heJobRealGroup.value ? routeGroups() : undefined
  let monitored = false
  try {
    const info = await refreshMonitorInfo(jobInfo.jobId)
    monitored = info?.monitored === true
  } catch {
    // 探测失败按未监控处理
  }
  if (!monitored) {
    const opt: JobOptData = {
      cluster_name: clusterName,
      jobId: String(jobInfo.jobId),
      ...(tgtUsername ? { target_username: tgtUsername } : {}),
      ...(groups ? { user_groups: groups } : {}),
    }
    void joblensJobOpt(opt).catch(() => {
      // 静默：采集触发失败不阻塞页面
    })
  }
}

async function loadJobData() {
  invalidJob.value = false
  jobNotFound.value = false
  loadError.value = false
  notFoundMessage.value = 'Job not found or no longer visible.'
  loadErrorMessage.value = 'Failed to load job data. Please check the network or backend service.'

  if (!/^\d+(\.\d+)?$/.test(jobId)) {
    invalidJob.value = true
    return
  }

  const data: JobExistData = {
    jobId: jobId,
    target_username: tgtUsername,
    cluster_name: clusterName,
  }
  if (heJobRealGroup.value) {
    data.user_groups = routeGroups()
  }

  fullscreenLoading.value = true
  try {
    const res: any = await jobIsExist(data)
    fullscreenLoading.value = false

    if (res.status === '200') {
      // 兼容 data 为数组（新版）或对象（旧版）两种格式
      const jobDetail = Array.isArray(res.data) ? res.data[0] : res.data
      applyJobInfo(jobDetail)
      // jobDetail 缺失或没有有效 jobId：这是数据异常，不应误报为“非法 jobid”。
      if (!jobInfo.jobId) {
        loadError.value = true
        loadErrorMessage.value = 'Job data was incomplete. Please retry.'
        return
      }
      initialize(parseServerTime(jobInfo.startTime)?.getTime())
      if (jobInfo.status === 'STOP') {
        if (!await adaptStopRange()) {
          await fetchMonitorData(jobInfo.jobId, false, {
            sections: getPollSections(),
          })
        }
      } else {
        await ensureCollection()
        await fetchMonitorData(jobInfo.jobId, false, {
          sections: getPollSections(),
        })
      }
      if (!hasAddedToHistory.value) addJobToHistory()
      startPolling()
    } else if (res.status === 'J05') {
      const record = res.data
      // 防御：历史记录缺字段时按数据异常处理，而不是误报为非法 jobid。
      if (!record || typeof record !== 'object' || !record.jobId) {
        loadError.value = true
        loadErrorMessage.value = 'Job record was incomplete. Please retry.'
        return
      }
      jobInfo.owner = record.owner || ''
      jobInfo.jobId = record.jobId || null
      jobInfo.status = 'STOP'
      jobInfo.startTime = record.startTime || null
      jobInfo.nodeIp = record.nodeIp || ''
      heJobRealGroup.value = record.HepJob_RealGroup || heJobRealGroup.value
      initialize(parseServerTime(record.startTime)?.getTime())
      if (!await adaptStopRange()) {
        await fetchMonitorData(jobInfo.jobId, false, {
          sections: getPollSections(),
        })
      }
      startPolling()
    } else if (res.status === 'J01') {
      // 后端确认作业不存在/不可见；保留后端 msg，避免误报为非法 ID。
      jobNotFound.value = true
      notFoundMessage.value = res.msg || 'Job not found or no longer visible.'
    } else {
      // J07（调度器暂不可用）/500/未知状态：可重试的加载失败，不是非法 ID。
      loadError.value = true
      loadErrorMessage.value = getFriendlyStatusMessage(
        res.status,
        res.msg,
        'Failed to load job data. Please check the network or backend service.',
      )
    }
  } catch (error) {
    fullscreenLoading.value = false
    loadErrorMessage.value = extractErrorMessage(
      error,
      'Failed to load job data. Please check the network or backend service.',
    )
    loadError.value = true
    jobInfo.jobId = jobId
    showError(error, 'Internet Error')
  }
}

/** 返回作业列表页 */
function goBackToList() {
  router.push('/joblens')
}

/** 打开管理员调试页（沿用当前查询参数） */
function openDebug() {
  router.push({ path: '/joblens/debug', query: route.query })
}

/** 重试加载作业数据 */
function retryLoad() {
  loadError.value = false
  invalidJob.value = false
  jobNotFound.value = false
  loadJobData()
}

// ============================================================
// 自动刷新
// ============================================================

function handleAutoRefreshChange(enabled: boolean) {
  if (enabled && jobInfo.status === 'STOP') return
  if (enabled) {
    clearStream()
    void resume()
  } else pause()
}

// ============================================================
// Tab 切换处理
// ============================================================

/**
 * 切换 tab 后触发图表 resize(关键)
 * el-tabs 默认用 v-show(display:none)隐藏非活动 tab,隐藏 tab 内的 ECharts
 * 初始化时容器尺寸为 0;切过去后 EchartsLine 的 ResizeObserver 通常会因
 * content-box 从 0 变实际值而自动触发 resize。
 * 此处在 nextTick 后 dispatch window resize 作为保险:
 * EchartsLine 默认 autoresize:true,已监听 window resize 事件,
 * 确保所有隐藏→可见的图表重新计算尺寸。
 */
function handleTabChange(): void {
  invalidatePanelWidth()
  // 已访问过的 tab 走增量补缺与尾部回查；未访问过的会话不存在，自然退化为整窗
  if (jobInfo.jobId) void fetchMonitorData(jobInfo.jobId, false, { isAutoRefresh: true })
  nextTick(() => {
    window.dispatchEvent(new Event('resize'))
  })
}

// ============================================================
// 数据清理
// ============================================================

/** 清空所有监控数据,DashboardView 声明式渲染会自动响应 chartData 变化 */

// ============================================================
// 事件处理
// ============================================================

/** 时间范围变化（右上角选择器） */
function handleTimeRangeChange(value: [string, string] | null) {
  clearStream()
  void select(value)
}

/**
 * 图表内滑选时间范围：与选择器共用 select() 写入链路。
 * 刻意不清空已提交数据：滑选只能落在当前可视窗口内（缩窗），旧图先保留，
 * 待需求窗口的增量/整窗数据原子提交后替换，避免整页空态闪烁；
 * 桶宽不变的缩窗甚至无需发起请求。
 */
function handleChartRangeSelect(range: DetailTimeRange) {
  void select([
    toISOWithTZ(new Date(range[0])),
    toISOWithTZ(new Date(range[1])),
  ])
}

// ============================================================
// 生命周期
// ============================================================

onMounted(async () => {
  window.addEventListener('resize', invalidatePanelWidth)
  startClock()
  startJobRuntimeClock()
  // 先加载 dashboard 配置和采集器映射,再加载作业数据(轮询 sections 依赖 collectorSectionMap)
  await loadDashboardConfig()
  loadJobData()
})

onUnmounted(() => {
  window.removeEventListener('resize', invalidatePanelWidth)
})

</script>

<style scoped>
/* ---- 页面容器 ----
   全宽，浅灰背景 */
.dashboard-container {
  width: 100%;
  background:
    radial-gradient(circle at 18% 0%, rgba(64, 158, 255, 0.1), transparent 28%),
    linear-gradient(180deg, #f5f8fc 0%, var(--bg-color) 38%, var(--bg-color) 100%);
  min-height: 100vh;
  padding: var(--spacing-lg);
  box-sizing: border-box;
}

/* ---- 多标签看板区域 ----
   看板内容撑满宽度 */
.dashboard-container > .el-alert {
  margin-bottom: var(--spacing-lg);
}

.detail-tabs {
  margin-top: var(--spacing-lg);
  border: 1px solid var(--border-color-lighter);
  border-radius: var(--border-radius-lg);
  box-shadow: var(--shadow-sm);
  overflow: hidden;
}

.detail-tabs :deep(.el-tabs__header) {
  background: rgba(255, 255, 255, 0.92);
}

.detail-tabs :deep(.el-tabs__content) {
  padding: var(--spacing-md);
  background: rgba(255, 255, 255, 0.76);
}

/* ---- 非法作业 ID 空状态容器 ---- */
.invalid-job-container {
  margin: var(--spacing-xl) auto;
  padding: var(--spacing-xl);
  background: var(--bg-color-white);
  border-radius: var(--border-radius-md);
  box-shadow: var(--shadow-sm);
  max-width: 640px;
}

/* ---- 响应式 ----
   移动端: 窄边距 + 纵向布局 */
@media (max-width: 768px) {
  .dashboard-container {
    padding: var(--spacing-md);
  }

  .detail-tabs {
    margin-top: var(--spacing-md);
  }

  .detail-tabs :deep(.el-tabs__content) {
    padding: var(--spacing-sm);
  }
}
</style>
