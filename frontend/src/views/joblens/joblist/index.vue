<!--
  JobList 主页面 — HTCondor 作业监控
  从 Vue2 Options API 完整迁移至 Vue3 Composition API (script setup)
  原位置: /home/nowzycc/code/inkfront-code/ui/src/views/screen/joblens/joblist/index.vue (726 行)
-->
<template>
  <div class="htcondor-monitor" v-loading="fullscreenLoading" element-loading-text="Loading...">
    <!-- 头部: 页面摘要 + 核心筛选 + 刷新按钮 -->
    <section class="header-panel" aria-label="Job list controls">
      <div class="header-copy">
        <div class="eyebrow">JobLens monitor</div>
        <h1 class="title">Job List</h1>
        <p class="subtitle">
          {{ displayClusterName || 'No cluster selected' }} · {{ filteredTotalJobs }} jobs in current result
        </p>
      </div>

      <div class="header-control-surface">
        <!-- 筛选条件 -->
        <div class="header-actions">
          <!-- 集群选择 -->
          <div class="filter-field">
            <span class="filter-label">Cluster</span>
            <el-select
              v-model="selectedCluster"
              placeholder="Select Cluster"
              clearable
              @change="handleClusterChange"
              class="filter-item"
            >
              <el-option
                v-for="c in clusterList"
                :key="c.name"
                :label="c.display_name || c.name"
                :value="c.name"
              />
            </el-select>
          </div>

          <!-- 用户组选择 -->
          <div class="filter-field">
            <span class="filter-label">User Group</span>
            <el-select
              v-model="selectedUserGroup"
              placeholder="Select User Group"
              clearable
              @change="handleUserGroupChange"
              class="filter-item"
            >
              <el-option
                v-for="item in userGroups"
                :key="item.group"
                :label="item.group"
                :value="item.group"
              />
            </el-select>
          </div>

          <!-- 管理员: 查询指定用户名的作业 -->
          <el-input
            v-if="isAdmin"
            placeholder="username"
            v-model="targetUsername"
            class="filter-item input-with-select"
            @keyup.enter="handleSearch"
          >
            <template #append>
              <el-button :icon="Search" aria-label="Search by username" @click="handleSearch" />
            </template>
          </el-input>
        </div>

        <!-- 刷新按钮 — 保留当前筛选条件，仅刷新数据 -->
        <el-button type="primary" @click="handleRefresh" class="refresh-btn" :loading="refreshLoading">
          <el-icon><Refresh /></el-icon> Refresh
        </el-button>
        <!-- Agent API 按钮 — 管理用户级 Agent Token（触发采集 + 生成数据链接） -->
        <el-button
          data-testid="agent-api-btn"
          class="agent-api-btn"
          @click="agentApiDialogVisible = true"
        >
          Agent API
        </el-button>
      </div>
    </section>

    <!-- 调度器部分不可用时，列表可能不完整：显式提示而不是静默空列表 -->
    <el-alert
      v-if="partialWarning"
      type="warning"
      :closable="false"
      show-icon
      class="partial-warning"
      title="Some scheduler data sources are currently unavailable; the job list may be incomplete."
    />

    <!-- 高级筛选栏（可折叠） -->
    <section class="advanced-filter-bar" aria-label="Advanced job filters">
      <div class="advanced-filter-toggle" @click="advancedFilterOpen = !advancedFilterOpen">
        <el-icon class="toggle-icon">
          <ArrowDown v-if="!advancedFilterOpen" />
          <ArrowUp v-else />
        </el-icon>
        <span>Advanced Filters</span>
      </div>
      <div v-show="advancedFilterOpen" class="advanced-filter-row">
        <el-input
          v-model="searchJobId"
          placeholder="Search Job ID"
          clearable
          class="filter-item"
          @input="debouncedApply"
          @keyup.enter="applyAdvancedFilters"
          @clear="applyAdvancedFilters"
        >
          <template #prefix>
            <el-icon><Search /></el-icon>
          </template>
        </el-input>
        <el-input
          v-model="searchWorkNode"
          placeholder="Search Work Node"
          clearable
          class="filter-item"
          @input="debouncedApply"
          @keyup.enter="applyAdvancedFilters"
          @clear="applyAdvancedFilters"
        />
        <el-select
          v-model="filterStatus"
          placeholder="Job Status"
          clearable
          class="filter-item"
          @change="applyAdvancedFilters"
        >
          <el-option label="RUNNING" value="RUNNING" />
          <el-option label="IDLE" value="IDLE" />
          <el-option label="HOLDING" value="HOLDING" />
          <el-option label="OTHER" value="OTHER" />
        </el-select>
        <el-date-picker
          v-model="submitTimeRange"
          type="datetimerange"
          range-separator="to"
          start-placeholder="Submit From"
          end-placeholder="Submit To"
          value-format="YYYY-MM-DDTHH:mm:ssZ"
          clearable
          class="filter-item-datetime"
          @change="applyAdvancedFilters"
        />
        <el-date-picker
          v-model="startTimeRange"
          type="datetimerange"
          range-separator="to"
          start-placeholder="Start From"
          end-placeholder="Start To"
          value-format="YYYY-MM-DDTHH:mm:ssZ"
          clearable
          class="filter-item-datetime"
          @change="applyAdvancedFilters"
        />
        <el-button @click="resetAdvancedFilters">Reset</el-button>
      </div>
    </section>

    <!-- 视图切换器 -->
    <div class="view-switcher">
      <el-radio-group v-model="activeView" size="default" @change="handleViewChange">
        <el-radio-button value="jobList">Running</el-radio-button>
        <el-radio-button value="monitorHistory">Monitoring / Monitored</el-radio-button>
      </el-radio-group>
    </div>

    <!-- 作业列表视图 -->
    <div v-show="activeView === 'jobList'" class="job-list-view">
      <!-- 统计信息卡片 -->
      <JobStatsCards :stats="stats" />

      <!-- 运行作业表格 -->
      <RunningJobTable
        :job-list="paginatedJobList"
        :live-rows="liveRows"
        :joblens-services="joblensServices"
        :services-state="servicesState"
        :job-status-map="jobStatusMap"
        :current-page="currentPage"
        :page-size="pageSize"
        :total="filteredTotalJobs"
        :load-error="loadError"
        :sort-by="sortBy"
        :sort-order="sortOrder"
        @monitor="monitorJob"
        @retry="fetchData()"
        @size-change="handleSizeChange"
        @current-change="handleCurrentChange"
        @sort-change="handleSortChange"
      />
    </div>

    <!-- 监视历史视图 -->
    <div v-show="activeView === 'monitorHistory'" class="job-list-view">
      <MonitorHistoryTable
        :data="paginatedHistoryData"
        :search-text="historySearchText"
        :archived="historyArchived"
        :can-edit="!isAdmin || !targetUsername.trim()"
        :current-page="historyCurrentPage"
        :page-size="historyPageSize"
        :total="filteredHistoryTotal"
        :load-error="historyLoadError"
        @view-detail="getJobDetail"
        @edit-note="editHistoryNote"
        @toggle-archive="toggleHistoryArchive"
        @update:archived="(val: boolean) => historyArchived = val"
        @retry="handleHistoryRetry"
        @size-change="handleHistorySizeChange"
        @current-change="handleHistoryCurrentChange"
        @update:search-text="(val: string) => historySearchText = val"
      />
    </div>

    <el-dialog v-model="noteDialogVisible" :title="`Note for ${noteRecord?.jobId || ''}`" width="min(95vw, 480px)">
      <el-input v-model="noteDraft" type="textarea" :rows="4" maxlength="500" show-word-limit placeholder="Add a note for this monitored job" />
      <template #footer>
        <el-button @click="noteDialogVisible = false">Cancel</el-button>
        <el-button type="primary" :loading="historySaving" @click="saveHistoryNote">Save</el-button>
      </template>
    </el-dialog>

    <!-- 监视器对话框 -->
    <el-dialog
      title="Job Monitor"
      v-model="monitorDialogVisible"
      width="min(95vw, 960px)"
      :before-close="handleMonitorClose"
    >
      <div v-if="currentJob">
        <!-- 作业基本信息 -->
        <el-descriptions :column="2" border>
          <el-descriptions-item label="Job ID">
            <el-tag size="small" type="info">{{ currentJob.jobId }}</el-tag>
          </el-descriptions-item>
          <el-descriptions-item label="Status">
            <el-tag :type="getStatusType(currentJob.jobStatus)" size="small">
              {{ currentJob.jobStatus }}
            </el-tag>
          </el-descriptions-item>
          <el-descriptions-item label="Submit Time">{{ formatServerTimeLocal(currentJob.jobSubmitTime) }}</el-descriptions-item>
          <el-descriptions-item label="Start Time">{{ formatServerTimeLocal(currentJob.jobStartTime) }}</el-descriptions-item>
          <el-descriptions-item label="Work Node">{{ currentJob.JobNodeList || '-' }}</el-descriptions-item>
          <el-descriptions-item label="Runtime">{{ calculateDuration(currentJob.jobStartTime) }}</el-descriptions-item>
        </el-descriptions>

        <!-- 引导文案：实时监控数据在详情页 -->
        <p class="monitor-hint">Live monitoring data (CPU / Memory / GPU / File IO / Network / IO Latency / FS Metadata) is available on the Details page.</p>
      </div>

      <template #footer>
        <span class="dialog-footer">
          <el-button @click="monitorDialogVisible = false">Close</el-button>
          <el-button type="primary" @click="getJobDetail(currentJob)">Details</el-button>
        </span>
      </template>
    </el-dialog>

    <!-- 详情对话框 -->
    <el-dialog title="Job Details" v-model="detailsDialogVisible" width="min(95vw, 800px)">
      <el-descriptions :column="1" border v-if="currentJob">
        <el-descriptions-item label="Full Job ID">{{ currentJob.jobId }}</el-descriptions-item>
        <el-descriptions-item label="Job Description">{{ currentJob.description || 'No description' }}</el-descriptions-item>
        <el-descriptions-item label="Command">
          <el-input type="textarea" :rows="3" v-model="currentJob.cmd" readonly />
        </el-descriptions-item>
        <el-descriptions-item label="Arguments">
          <el-input type="textarea" :rows="3" v-model="currentJob.args" readonly />
        </el-descriptions-item>
        <el-descriptions-item label="Output Path">{{ currentJob.output || 'Not specified' }}</el-descriptions-item>
        <el-descriptions-item label="Error Path">{{ currentJob.error || 'Not specified' }}</el-descriptions-item>
      </el-descriptions>
      <template #footer>
        <span class="dialog-footer">
          <el-button @click="detailsDialogVisible = false">Close</el-button>
        </span>
      </template>
    </el-dialog>

    <!-- Agent API 弹窗 — 用户级 token 管理 + collect/share 用法 -->
    <AgentApiDialog v-model="agentApiDialogVisible" />
  </div>
</template>

<script setup lang="ts">
  /**
   * JobList 主页面 — HTCondor 作业监控
   *
   * 核心功能:
   * - 集群/服务节点/用户组三重筛选
   * - 30 秒自动刷新（静默模式，不显示 loading，页面不可见时暂停）
   * - 监视器对话框（作业基本信息 + 详情页入口）
   * - 作业详情新标签页打开
   * - 并发查询作业监视状态
   * - 客户端分页 + 服务端数据
   */
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Search, Refresh, ArrowDown, ArrowUp } from '@element-plus/icons-vue'
import { useAuth } from '@/composables/useAuth'
import {
  getClusters,
  getHtcJobs,
  getJoblensServices,
  getUserGroups,
  getJobsAreMonitoring,
  fetchRunningJobsLive,
  updateMonitorRecordNote,
  updateMonitorRecordArchive,
} from '@/api/joblens'
import type { HtcJobQuery, JobLiveRow, JobsAreMonitoringData } from '@/api/joblens'
import { calculateDuration, getStatusType, getShortHostname } from '@/utils/format'
import { formatServerTimeLocal } from '@/domain/datetime'
import { JOB_LIST_REFRESH_INTERVAL } from '@/utils/constants'
import { showError } from '@/utils/errors'
import { ElMessage } from 'element-plus'
import { useMonitorHistory } from './composables/useMonitorHistory'
import { resolveClusterQueryValue, resolveInitialCluster } from './clusterNav'
import { createRequestGuard } from './requestGuards'
import type { ServicesState } from './components/operationGate'
import JobStatsCards from './components/JobStatsCards.vue'
import RunningJobTable from './components/RunningJobTable.vue'
import MonitorHistoryTable from './components/MonitorHistoryTable.vue'
import AgentApiDialog from './components/AgentApiDialog.vue'

// ============================================================
// 认证状态
// ============================================================

const { isAdmin, groups: authGroups, initialize } = useAuth()

const route = useRoute()
const router = useRouter()

// ============================================================
// 集群/服务/用户组状态
// ============================================================

/** 集群列表 */
const clusterList = ref<{ name: string; display_name?: string }[]>([])
/** 当前选中的集群 */
const selectedCluster = ref('')
/** 所有集群名称列表 */
const clusters = ref<string[]>([])

/** JobLens 服务节点列表（短主机名） */
const joblensServices = ref<string[]>([])
/** 服务健康门状态：pending=列表加载中 / ready=就绪 / error=加载失败（P1-4：与「超出范围」区分） */
const servicesState = ref<ServicesState>('pending')

/** 用户组列表 */
const userGroups = ref<{ group: string }[]>([])
/** 当前选中的用户组 */
const selectedUserGroup = ref('')

/** 管理员查询目标用户名 */
const targetUsername = ref('')

// ============================================================
// 作业列表状态
// ============================================================

/** 当前页作业列表（后端服务端分页返回） */
const currentPageJobs = ref<any[]>([])
/** 是否有调度器数据源不可用（后端 partial=true），此时列表可能不完整 */
const partialWarning = ref(false)
/** 筛选后的作业总数（后端返回） */
const totalJobs = ref(0)
/** 当前页码 */
const currentPage = ref(1)
/** 每页条数 */
const pageSize = ref(20)
/** 排序字段 */
const sortBy = ref('jobSubmitTime')
/** 排序方向 */
const sortOrder = ref<'asc' | 'desc'>('desc')
/** 高级筛选栏展开状态 */
const advancedFilterOpen = ref(false)
/** JobID 搜索关键字 */
const searchJobId = ref('')
/** WorkNode 搜索关键字 */
const searchWorkNode = ref('')
/** 提交时间范围 [start, end]，格式 YYYY-MM-DD HH:mm:ss */
const submitTimeRange = ref<[string, string] | null>(null)
/** 开始时间范围 [start, end] */
const startTimeRange = ref<[string, string] | null>(null)
/** 作业状态筛选（服务端） */
const filterStatus = ref('')
/** 作业监视状态映射: { jobId: { is_monitoring, time_diff } } */
const jobStatusMap = ref<Record<string, any>>({})

/** RUNNING 作业实时样本（running_jobs_live），按复合键合并进表格实时资源列 */
const liveRows = ref<JobLiveRow[]>([])

/** 全屏加载状态 */
const fullscreenLoading = ref(false)
/** Agent API 弹窗可见性 */
const agentApiDialogVisible = ref(false)
const noteDialogVisible = ref(false)
const noteRecord = ref<{ id: number; jobId: string } | null>(null)
const noteDraft = ref('')
const historySaving = ref(false)
/** 刷新按钮加载状态（与全屏 loading 分离，仅反馈刷新操作本身） */
const refreshLoading = ref(false)

/** 数据加载失败标记：与空数据区分，用于展示错误空态与重试按钮 */
const loadError = ref(false)

// 请求作用域守卫（fix1 必修5）：切簇/卸载时 invalidate 立即作废在途令牌，
// 旧响应写回前 isValid 校验必拒，旧列表/用户组/live 不得串到新集群名下
const listGuard = createRequestGuard()
const userGroupGuard = createRequestGuard()
const liveGuard = createRequestGuard()
/** 轮询进行中锁：上一次静默刷新未完成时跳过本次，防止请求堆叠 */
let refreshInFlight = false
/** 作业监视状态查询批次号：翻页/数据变化后旧批次的响应不再合并 */
let statusFetchBatch = 0

/** 统计信息 */
const stats = ref({
  total: 0,
  running: 0,
  idle: 0,
  holding: 0,
  completed: 0,
  other: 0,
})

// ============================================================
// 监视器对话框状态
// ============================================================

/** 监视器对话框可见性 */
const monitorDialogVisible = ref(false)
/** 详情对话框可见性 */
const detailsDialogVisible = ref(false)
/** 当前选中作业 */
const currentJob = ref<any>(null)
/** 自动刷新定时器 */
let autoRefreshTimer: ReturnType<typeof setInterval> | null = null

// ============================================================
// 监视历史状态
// ============================================================

/** 当前活动视图: jobList | monitorHistory */
const activeView = ref('jobList')

// 监控历史子域（列表 + 客户端筛选/分页，composable 管理）
const {
  historyCurrentPage,
  historyPageSize,
  historySearchText,
  historyArchived,
  historyLoadError,
  paginatedHistoryData,
  filteredHistoryTotal,
  getUserJobHistory,
  handleHistoryRetry,
  handleHistorySizeChange,
  handleHistoryCurrentChange,
} = useMonitorHistory({ targetUsername, fullscreenLoading })

function editHistoryNote(row: { id: number; jobId: string; note: string }) {
  noteRecord.value = row
  noteDraft.value = row.note || ''
  noteDialogVisible.value = true
}

async function saveHistoryNote() {
  if (!noteRecord.value || historySaving.value) return
  historySaving.value = true
  try {
    await updateMonitorRecordNote(noteRecord.value.id, noteDraft.value)
    noteDialogVisible.value = false
    await getUserJobHistory(true)
    ElMessage.success('Note saved')
  } catch (error) {
    showError(error, 'Failed to save note')
  } finally {
    historySaving.value = false
  }
}

async function toggleHistoryArchive(row: { id: number; archived: boolean }) {
  if (historySaving.value) return
  historySaving.value = true
  try {
    await updateMonitorRecordArchive(row.id, !row.archived)
    await getUserJobHistory(true)
    ElMessage.success(row.archived ? 'Job restored' : 'Job archived')
  } catch (error) {
    showError(error, 'Failed to update archive')
  } finally {
    historySaving.value = false
  }
}

// ============================================================
// 计算属性
// ============================================================

/** 当前页显示的作业列表（服务端分页，直接使用后端返回） */
const paginatedJobList = computed(() => currentPageJobs.value)

/** 筛选后的作业总数（服务端返回） */
const filteredTotalJobs = computed(() => totalJobs.value)

/** 当前集群的显示名称 */
const displayClusterName = computed(() => {
  const cluster = clusterList.value.find(c => c.name === selectedCluster.value)
  return cluster ? (cluster.display_name || cluster.name) : selectedCluster.value
})

// ============================================================
// 监听器
// ============================================================

/** 监听分页数据变化，自动触发并发状态查询 */
watch(paginatedJobList, (newVal) => {
  fetchPageJobStatus(newVal)
}, { immediate: true })

/** 普通用户直接使用认证 session 中的用户组；auth 初始化完成后同步到下拉框 */
watch(authGroups, (newGroups) => {
  if (!isAdmin.value || !targetUsername.value.trim()) {
    userGroups.value = newGroups.map(group => ({ group }))
    ensureDefaultUserGroup()
  }
}, { immediate: true })

// ============================================================
// 生命周期
// ============================================================

onMounted(async () => {
  try {
    await initialize()
  } catch (error) {
    console.error('Auth initialize error:', error)
    return
  }

  await fetchClusters()
  // F6：读取并校验 URL ?cluster= —— 有效值在第一次 query_job/live 请求前生效；
  // 无值/无效值安全回退默认首集群（fetchClusters 已选中，不改写 URL）
  const requestedCluster = resolveInitialCluster(resolveClusterQueryValue(route.query.cluster), clusters.value)
  if (requestedCluster && requestedCluster !== selectedCluster.value) {
    selectedCluster.value = requestedCluster
  }
  // 首屏即拉取服务节点列表，用于判断作业是否在可监视范围内
  getJobLensServices()
  // 集群加载完成后主动触发数据加载
  if (selectedCluster.value) {
    await fetchUserGroups()
    await fetchData()
  }

  // 30 秒自动刷新
  autoRefreshTimer = setInterval(() => {
    // 页面不可见（后台标签页）时暂停轮询，避免空转请求
    if (document.hidden) return
    if (!monitorDialogVisible.value) refreshData()
  }, JOB_LIST_REFRESH_INTERVAL)
})

onBeforeUnmount(() => {
  if (autoRefreshTimer) clearInterval(autoRefreshTimer)
  if (searchDebounceTimer) clearTimeout(searchDebounceTimer)
  // 卸载后旧在途响应一律失效，不写回已销毁页面状态（fix1 必修5）
  listGuard.invalidate()
  userGroupGuard.invalidate()
  liveGuard.invalidate()
})

// ============================================================
// 集群相关
// ============================================================

/** 获取集群列表，自动选中第一个 */
async function fetchClusters() {
  try {
    const raw = await getClusters()
    if (!Array.isArray(raw)) {
      clusterList.value = []
    } else if (raw.length > 0 && typeof raw[0] === 'string') {
      clusterList.value = (raw as unknown as string[]).map(name => ({ name, display_name: name }))
    } else {
      // wire 行 {name,display_name,type,tags}（api/jobs getClusters 真实类型），展示取 name/display_name
      clusterList.value = raw.map(row => ({ name: row.name, display_name: row.display_name }))
    }
    clusters.value = clusterList.value.map(c => c.name)
    if (clusterList.value.length > 0 && !selectedCluster.value) {
      selectedCluster.value = clusterList.value[0].name
    }
  } catch (error: any) {
    showError(error, 'Failed to fetch cluster list')
  }
}

/** 集群切换共用路径：先失效全部在途请求（fix1 必修5——live 不等新列表成功才递增代次，
 * 切簇瞬间 A 的在途 live/列表/用户组响应即被拒，不串到 B 名下），再清空旧列表/筛选状态
 * 并重拉；不含 URL 回写，调用方各自处理 */
function switchCluster() {
  listGuard.invalidate()
  userGroupGuard.invalidate()
  liveGuard.invalidate()
  selectedUserGroup.value = ''
  userGroups.value = []
  currentPage.value = 1
  currentPageJobs.value = []
  totalJobs.value = 0
  jobStatusMap.value = {}
  liveRows.value = []
  loadError.value = false
  historyLoadError.value = false
  stats.value = { total: 0, running: 0, idle: 0, holding: 0, completed: 0, other: 0 }
  searchJobId.value = ''
  searchWorkNode.value = ''
  submitTimeRange.value = null
  startTimeRange.value = null
  filterStatus.value = ''
  fetchUserGroups()
  fetchData()
}

/** 集群下拉切换: 回写 URL（replace 视图状态，与 overview 页同语义）后走共用切换路径。
 * watcher 读回时 requested === selectedCluster 已成立 → no-op，无自激循环 */
function handleClusterChange() {
  void router.replace({ query: { ...route.query, cluster: selectedCluster.value } })
  switchCluster()
}

// 同页 query-only 变化 / 浏览器返回恢复（F6）：读回并校验 ?cluster=。
// 无值或与当前一致 → no-op；无效值安全忽略（保持当前选择，不产生请求）
watch(() => route.query.cluster, (raw) => {
  const requested = resolveClusterQueryValue(raw)
  if (!requested || requested === selectedCluster.value) return
  if (resolveInitialCluster(requested, clusters.value) !== requested) return
  selectedCluster.value = requested
  switchCluster()
})

// ============================================================
// 用户组相关
// ============================================================

/** 获取用户组列表 */
async function fetchUserGroups() {
  const token = userGroupGuard.begin()
  try {
    if (!isAdmin.value || !targetUsername.value.trim()) {
      if (!userGroupGuard.isValid(token)) return
      userGroups.value = authGroups.value.map(group => ({ group }))
      ensureDefaultUserGroup()
      return
    }
    const query: HtcJobQuery = {
      target_username: targetUsername.value,
      cluster_name: selectedCluster.value,
    }
    const res: any = await getUserGroups(query)
    if (!userGroupGuard.isValid(token)) return
    // 后端返回格式: { userGroups: [{ group: string }] }
    userGroups.value = res.userGroups || []
    ensureDefaultUserGroup()
  } catch (error: any) {
    if (!userGroupGuard.isValid(token)) return
    showError(error, 'Failed to fetch user groups')
  }
}

/** 无选中用户组时默认选中第一个，避免上来展示为空 */
function ensureDefaultUserGroup() {
  const groups = userGroups.value
  if (groups.length === 0) return
  const stillValid = groups.some(item => item.group === selectedUserGroup.value)
  if (!selectedUserGroup.value || !stillValid) {
    selectedUserGroup.value = groups[0].group
  }
}

/** 搜索按钮: 清空当前用户组，重新获取用户组和数据 */
async function handleSearch() {
  selectedUserGroup.value = ''
  await fetchUserGroups()
  refreshData()
}

/** 刷新按钮: 保留当前筛选条件，仅刷新数据。与 handleSearch 不同，不清空 selectedUserGroup */
async function handleRefresh() {
  refreshLoading.value = true
  try {
    if (activeView.value === 'jobList') {
      await fetchData(true, true)
    } else if (activeView.value === 'monitorHistory') {
      await getUserJobHistory(true)
    }
  } finally {
    refreshLoading.value = false
  }
}

/** 用户组切换: 重置页码，重新获取数据 */
function handleUserGroupChange() {
  currentPage.value = 1
  fetchData()
}

// ============================================================
// 作业数据相关
// ============================================================

/** 获取 HTCondor 作业列表 */
async function fetchData(silent = false, forceRefresh = false) {
  const token = listGuard.begin()
  if (!silent) {
    fullscreenLoading.value = true
  }

  try {
    const query: HtcJobQuery = {
      cluster_name: selectedCluster.value,
      page: currentPage.value,
      limit: pageSize.value,
      target_username: targetUsername.value,
      user_groups: selectedUserGroup.value ? [selectedUserGroup.value] : undefined,
      sort_by: sortBy.value,
      sort_order: sortOrder.value,
      status: filterStatus.value || undefined,
      job_id: searchJobId.value.trim() || undefined,
      work_node: searchWorkNode.value.trim() || undefined,
      submit_time_start: submitTimeRange.value?.[0] || undefined,
      submit_time_end: submitTimeRange.value?.[1] || undefined,
      start_time_start: startTimeRange.value?.[0] || undefined,
      start_time_end: startTimeRange.value?.[1] || undefined,
      force_refresh: forceRefresh ? true : undefined,
    }

    const res: any = await getHtcJobs(query)
    if (!listGuard.isValid(token)) return

    if (!silent) {
      fullscreenLoading.value = false
    }
    loadError.value = false

    // 后端返回格式: { joblist: [], total: number, stats: {...}, partial?: boolean }
    currentPageJobs.value = Array.isArray(res.joblist) ? res.joblist : []
    partialWarning.value = res.partial === true
    totalJobs.value = typeof res.total === 'number' ? res.total : 0
    if (res.stats) {
      stats.value = {
        total: res.stats.total ?? 0,
        running: res.stats.running ?? 0,
        idle: res.stats.idle ?? 0,
        holding: res.stats.holding ?? 0,
        completed: res.stats.completed ?? 0,
        other: res.stats.other ?? 0,
      }
    }

    // 同轮刷新 RUNNING 实时样本：与列表刷新同一流程（手动刷新/翻页/30s 轮询），
    // 不新增独立定时器
    void fetchLiveRows()
  } catch (error: any) {
    if (!listGuard.isValid(token)) return
    if (!silent) {
      fullscreenLoading.value = false
    }
    partialWarning.value = false
    loadError.value = true
    showError(error, 'Failed to fetch job list')
  }
}

/**
 * 拉取 RUNNING 作业实时样本（running_jobs_live）。
 * 由 fetchData 成功路径触发，共用列表刷新节奏（30s 轮询/翻页/手动刷新），无独立定时器；
 * 失败保留上一轮样本（最多滞后一个周期），仅记录日志，不打断列表加载。
 */
async function fetchLiveRows() {
  const token = liveGuard.begin()
  try {
    const rows = await fetchRunningJobsLive(
      selectedCluster.value,
      // 管理员代查时透传目标用户名，授权口径与 fetchPageJobStatus 一致
      isAdmin.value ? (targetUsername.value.trim() || undefined) : undefined,
    )
    if (!liveGuard.isValid(token)) return
    liveRows.value = rows
  } catch (error) {
    if (!liveGuard.isValid(token)) return
    console.error('Running jobs live fetch failed:', error)
  }
}

/** 获取 JobLens 服务节点列表（按字典序排序，便于下游 Set 快速匹配与下拉展示） */
async function getJobLensServices() {
  try {
    const res: any = await getJoblensServices()
    if (!Array.isArray(res)) {
      servicesState.value = 'error'
      return
    }
    const hosts: string[] = []
    for (const item of res) {
      // 旧版后端返回 { host, status }，新版返回 { service_name, status }
      const host = item.host || item.service_name || ''
      if (item.status === 'healthy' && host) {
        hosts.push(getShortHostname(host))
      }
    }
    hosts.sort()
    joblensServices.value = hosts
    servicesState.value = 'ready'
  } catch (error: any) {
    servicesState.value = 'error'
    showError(error, 'Failed to fetch service list')
  }
}

/** 视图切换处理 */
function handleViewChange(view: string) {
  if (view === 'jobList') {
    fetchData()
  } else if (view === 'monitorHistory') {
    getUserJobHistory()
  }
}

// ============================================================
// 排序切换
// ============================================================

/** 表头排序变化 → 记录并服务端重新查询 */
function handleSortChange(payload: { sortBy: string; sortOrder: 'asc' | 'desc' }) {
  sortBy.value = payload.sortBy
  sortOrder.value = payload.sortOrder
  currentPage.value = 1
  fetchData()
}

// ============================================================
// 高级筛选
// ============================================================

/** 高级筛选防抖定时器（复用单实例，避免泄漏） */
let searchDebounceTimer: ReturnType<typeof setTimeout> | null = null

/** 防抖应用高级筛选：输入 ~400ms 后触发服务端查询 */
function debouncedApply() {
  if (searchDebounceTimer) clearTimeout(searchDebounceTimer)
  searchDebounceTimer = setTimeout(() => {
    applyAdvancedFilters()
  }, 400)
}

/** 应用高级筛选：重置到第 1 页并服务端重新查询 */
function applyAdvancedFilters() {
  if (searchDebounceTimer) {
    clearTimeout(searchDebounceTimer)
    searchDebounceTimer = null
  }
  currentPage.value = 1
  fetchData()
}

/** 重置全部高级筛选条件 */
function resetAdvancedFilters() {
  searchJobId.value = ''
  searchWorkNode.value = ''
  submitTimeRange.value = null
  startTimeRange.value = null
  filterStatus.value = ''
  currentPage.value = 1
  fetchData()
}

// ============================================================
// 数据刷新
// ============================================================

/** 刷新数据（静默模式，不显示 loading）。带进行中锁，避免轮询与手动操作并发堆叠 */
async function refreshData() {
  if (refreshInFlight) return
  refreshInFlight = true
  try {
    getJobLensServices()

    if (activeView.value === 'jobList') {
      await fetchData(true) // 后台静默刷新
    } else if (activeView.value === 'monitorHistory') {
      await getUserJobHistory(true) // 后台静默刷新
    }
  } finally {
    refreshInFlight = false
  }
}

// ============================================================
// 分页
// ============================================================

function handleSizeChange(val: number) {
  pageSize.value = val
  currentPage.value = 1
  fetchData()
}

function handleCurrentChange(val: number) {
  currentPage.value = val
  fetchData()
}

// ============================================================
// 监视器
// ============================================================

/** 打开监视器对话框 */
function monitorJob(job: any) {
  currentJob.value = job
  monitorDialogVisible.value = true
}

/** 关闭监视器对话框 */
function handleMonitorClose() {
  monitorDialogVisible.value = false
}

// ============================================================
// 作业详情
// ============================================================

/** 在新标签页打开作业详情 */
function getJobDetail(jobDetail: any) {
  if (!jobDetail) return

  // 同步集群选择，避免历史记录与下拉框不匹配
  if (jobDetail.cluster_name && clusters.value.includes(jobDetail.cluster_name)) {
    selectedCluster.value = jobDetail.cluster_name
  }

  // 兼容作业列表（HepJob_RealGroup）和历史记录（user_groups）两种数据来源
  const realGroup = jobDetail.HepJob_RealGroup || jobDetail.user_groups || ''
  // 历史记录中有 cluster_name 字段，优先使用；否则使用当前选中的集群
  const clusterName = jobDetail.cluster_name || displayClusterName.value || ''
  const url = `/joblens/detail?jobid=${encodeURIComponent(jobDetail.jobId)}&tgt_username=${encodeURIComponent(jobDetail.owner || '')}&cluster_name=${encodeURIComponent(clusterName)}&real_group=${encodeURIComponent(realGroup)}`
  window.open(url, '_blank')
  monitorDialogVisible.value = false
}

// ============================================================
// 并发作业状态查询
// ============================================================

/**
 * 批量查询当前页 RUNNING 作业的监视状态（单次请求替代逐行 N+1）。
 *
 * - 只查询 Operation 列需要状态的行：RUNNING 且有工作节点；
 *   其余行（非 RUNNING / 无节点）按钮恒禁用，无需状态；
 * - 不查 ES：is_monitoring 由后端按调度器授权结果判定；
 * - statusFetchBatch 仍是翻页/数据变化后的旧响应失效保护（非单飞合并，
 *   批量请求本身已消除请求堆叠）。
 */
async function fetchPageJobStatus(pageData: any[]) {
  if (!Array.isArray(pageData) || pageData.length === 0) return

  const targets = pageData.filter(job => job.jobStatus === 'RUNNING' && job.JobNodeList)
  if (targets.length === 0) return

  // 新批次自增，使之前批次的响应全部失效
  const batch = ++statusFetchBatch

  const markAllFailed = () => {
    const failed: Record<string, any> = {}
    for (const job of targets) {
      failed[job.jobId] = { is_monitoring: false, _error: true }
    }
    jobStatusMap.value = { ...jobStatusMap.value, ...failed }
  }

  try {
    const payload: JobsAreMonitoringData = {
      cluster_name: selectedCluster.value,
      // 管理员代查时透传目标用户名；统一使用原始集群名（display_name 只用于展示）
      jobs: targets.map(job => ({
        jobId: job.jobId,
        user_groups: job.HepJob_RealGroup ? [job.HepJob_RealGroup] : [],
      })),
    }
    if (isAdmin.value && targetUsername.value.trim()) {
      payload.target_username = targetUsername.value.trim()
    }

    const response = await getJobsAreMonitoring(payload)
    if (batch !== statusFetchBatch) return

    const statuses = response?.data?.statuses
    if (response?.status !== '200' || !statuses) {
      // HTTP 层错误已被 axios 拦截器归一为 resolved envelope，走这里标记失败态
      markAllFailed()
      return
    }
    jobStatusMap.value = {
      ...jobStatusMap.value,
      ...statuses,
    }
  } catch (error) {
    if (batch !== statusFetchBatch) return
    console.error('Batch job status query failed:', error)
    markAllFailed()
  }
}
</script>

<style scoped>
/* ---- 筛选条件区域 ----
   紧凑排列，作为头部控制面的第一行 */
.header-actions {
  display: flex;
  align-items: flex-end;
  gap: var(--spacing-md);
  justify-content: flex-end;
  flex-wrap: wrap;
}

.filter-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.filter-label {
  font-size: var(--font-size-sm);
  color: var(--text-color-secondary);
  font-weight: 600;
}

.filter-item {
  width: 200px;
}

/* ---- 主容器 ----
    固定视口高度（扣除顶部导航），flex 列布局；
    内部区域自行滚动，避免整页滚动把筛选栏卷到固定导航栏下方 */
.htcondor-monitor {
  padding: var(--spacing-lg);
  background:
    radial-gradient(circle at 18% 0%, rgba(64, 158, 255, 0.12), transparent 28%),
    linear-gradient(180deg, #f5f8fc 0%, var(--bg-color) 38%, var(--bg-color) 100%);
  height: calc(100vh - var(--header-height));
  box-sizing: border-box;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

/* ---- 作业列表 / 监视历史视图容器 ----
   撑满剩余高度，内部再做 flex 列布局，让表格区吃满空间 */
.job-list-view {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

/* 统计卡片固定高度，不被压缩 */
.job-list-view > :first-child {
  flex-shrink: 0;
}

/* 表格组件根节点撑满剩余高度，内部自行滚动 */
.job-list-view > :last-child {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

/* ---- 视图切换器 ----
   左对齐，底部间距 */
.view-switcher {
  margin-bottom: var(--spacing-md);
  display: flex;
  justify-content: flex-start;
  padding: 0 var(--spacing-sm);
  flex-shrink: 0;
}

/* ---- 头部区域 ----
   页面摘要与核心控制分离，减少一行塞满导致的扫读负担 */
.header-panel {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: var(--spacing-lg);
  margin-bottom: var(--spacing-lg);
  padding: var(--spacing-lg);
  border: 1px solid var(--border-color-lighter);
  border-radius: var(--border-radius-lg);
  background: rgba(255, 255, 255, 0.92);
  box-shadow: var(--shadow-sm);
  backdrop-filter: blur(8px);
  flex-shrink: 0;
}

.header-copy {
  min-width: 220px;
}

.eyebrow {
  margin-bottom: var(--spacing-xs);
  color: var(--primary-color-dark);
  font-size: var(--font-size-xs);
  font-weight: 700;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}

.subtitle {
  margin-top: var(--spacing-xs);
  color: var(--text-color-secondary);
  font-size: var(--font-size-md);
}

.header-control-surface {
  display: flex;
  align-items: flex-end;
  justify-content: flex-end;
  gap: var(--spacing-md);
  flex: 1;
  min-width: 0;
}

.header-panel :deep(.el-input__wrapper),
.header-panel :deep(.el-select__wrapper),
.advanced-filter-bar :deep(.el-input__wrapper),
.advanced-filter-bar :deep(.el-select__wrapper) {
  box-shadow: 0 0 0 1px var(--border-color-lighter) inset;
}

.header-panel :deep(.el-input__wrapper:hover),
.header-panel :deep(.el-select__wrapper:hover),
.advanced-filter-bar :deep(.el-input__wrapper:hover),
.advanced-filter-bar :deep(.el-select__wrapper:hover) {
  box-shadow: 0 0 0 1px var(--primary-color-light) inset;
}

.header-panel :deep(.el-input__wrapper.is-focus),
.header-panel :deep(.el-select__wrapper.is-focused),
.advanced-filter-bar :deep(.el-input__wrapper.is-focus),
.advanced-filter-bar :deep(.el-select__wrapper.is-focused) {
  box-shadow: 0 0 0 1px var(--primary-color) inset;
}

/* 兼容旧类名，避免其他深层样式断裂 */
.header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-bottom: var(--spacing-lg);
  padding-bottom: var(--spacing-md);
  border-bottom: 1px solid var(--border-color-light);
  flex-shrink: 0;
}

/* 调度器部分不可用时的提示条 */
.partial-warning {
  flex-shrink: 0;
  margin-bottom: var(--spacing-md);
}

/* ---- 高级筛选栏 ----
   折叠时仅占切换行高度；flex-shrink:0 不侵蚀表格空间 */
.advanced-filter-bar {
  flex-shrink: 0;
  padding: var(--spacing-sm) var(--spacing-md);
  margin-bottom: var(--spacing-md);
  border: 1px solid var(--border-color-lighter);
  border-radius: var(--border-radius-lg);
  background: rgba(255, 255, 255, 0.86);
}

.advanced-filter-toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
  font-weight: 600;
  user-select: none;
  transition: color var(--transition-fast);
}

.advanced-filter-toggle:hover {
  color: var(--primary-color);
}

.advanced-filter-toggle .toggle-icon {
  font-size: 14px;
}

.advanced-filter-row {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  align-items: center;
  margin-top: var(--spacing-sm);
}

.filter-item-datetime {
  width: 360px;
}

/* ---- 标题 ----
   大号粗体，深色 */
.title {
  font-size: 28px;
  font-weight: 700;
  color: var(--text-color-primary);
  margin: 0;
  line-height: 1.15;
  letter-spacing: -0.02em;
}

/* ---- 刷新按钮 ----
   主题蓝色 */
.refresh-btn {
  background: var(--primary-color);
  border-color: var(--primary-color);
  box-shadow: 0 8px 18px rgba(64, 158, 255, 0.22);
  transition:
    transform var(--transition-fast),
    box-shadow var(--transition-fast),
    background-color var(--transition-fast);
  white-space: nowrap;
}

.refresh-btn:hover {
  transform: translateY(-1px);
  box-shadow: 0 10px 22px rgba(64, 158, 255, 0.28);
}

.refresh-btn:active {
  transform: translateY(0);
  box-shadow: 0 6px 14px rgba(64, 158, 255, 0.2);
}

/* ---- 监视器对话框引导文案 ---- */
.monitor-hint {
  margin-top: var(--spacing-md);
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
}

/* ---- 资源使用数字 ----
   大号粗体，深色 */
.resource-number {
  font-size: 28px;
  font-weight: 600;
  color: var(--text-color-primary);
  margin-bottom: var(--spacing-xs);
}

/* ---- 资源使用标签 ----
   中灰色，标准字号 */
.resource-label {
  color: var(--text-color-regular);
  font-size: var(--font-size-md);
}

/* ---- 响应式 ----
   缩小筛选框宽度 */
@media (max-width: 1200px) {
  .filter-item {
    width: 160px;
  }
  .filter-item-datetime {
    width: 280px;
  }

  .header-panel {
    flex-direction: column;
  }

  .header-control-surface {
    width: 100%;
    justify-content: space-between;
  }
}

@media (max-width: 768px) {
  .htcondor-monitor {
    height: auto;
    min-height: calc(100vh - var(--header-height));
    overflow: visible;
    padding: var(--spacing-md);
  }

  .header-panel {
    padding: var(--spacing-md);
  }

  .header-control-surface,
  .header-actions,
  .advanced-filter-row {
    flex-direction: column;
    align-items: stretch;
  }

  .filter-item,
  .filter-item-datetime,
  .refresh-btn {
    width: 100% !important;
    max-width: 100%;
  }

  .advanced-filter-row :deep(.el-date-editor.el-input__wrapper) {
    width: 100% !important;
    max-width: 100%;
  }

  .view-switcher {
    padding: 0;
    overflow-x: auto;
  }

  .advanced-filter-bar {
    padding: var(--spacing-sm);
  }

  .title {
    font-size: var(--font-size-xxl);
  }
}
</style>
