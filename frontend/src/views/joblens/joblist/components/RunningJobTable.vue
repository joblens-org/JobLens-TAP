<!--
  RunningJobTable - 运行作业表格组件
  展示当前运行的 HTCondor 作业列表，支持监视操作
  从 Vue2 Options API 迁移，使用 script setup 语法
-->
<template>
  <div class="running-job-table">
    <!-- 表格容器 -->
    <div class="table-wrapper">
      <div class="table-container">
        <el-table
          :data="jobList"
          border
          height="100%"
          class="wide-centered-table"
          :header-cell-style="headerCellStyle"
          :cell-style="{ padding: '12px 0' }"
          :default-sort="defaultSort"
          @sort-change="handleSortChange"
        >
          <!-- 空状态：区分「无数据」与「加载失败」 -->
          <template #empty>
            <el-empty
              v-if="loadError"
              description="Failed to load job data"
              :image-size="80"
            >
              <el-button type="primary" size="small" @click="$emit('retry')">Retry</el-button>
            </el-empty>
            <el-empty
              v-else
              description="No jobs found"
              :image-size="80"
            >
              <span class="empty-hint">Try adjusting the filters or cluster selection.</span>
            </el-empty>
          </template>

          <!-- Job ID 列 -->
          <el-table-column
            prop="jobId"
            label="Job ID"
            class-name="job-id-cell"
            min-width="120"
            :resizable="true"
            :show-overflow-tooltip="true"
            sortable="custom"
          />

          <!-- 作业状态列 — 颜色编码标签 -->
          <el-table-column
            prop="jobStatus"
            label="Job Status"
            align="center"
            min-width="105"
            :resizable="true"
            sortable="custom"
          >
            <template #default="{ row }">
              <el-tag
                :type="getStatusType(row.jobStatus)"
                size="small"
                effect="plain"
              >
                {{ row.jobStatus }}
              </el-tag>
            </template>
          </el-table-column>

          <!-- 用户组列 -->
          <el-table-column
            prop="HepJob_RealGroup"
            label="HepJob_RealGroup"
            class-name="time-cell"
            min-width="120"
            :resizable="true"
            :show-overflow-tooltip="true"
          >
            <template #default="{ row }">{{ row.HepJob_RealGroup || '-' }}</template>
          </el-table-column>

          <!-- 提交时间列 -->
          <el-table-column
            prop="jobSubmitTime"
            label="Submit Time"
            class-name="time-cell"
            min-width="155"
            :resizable="true"
            :show-overflow-tooltip="true"
            sortable="custom"
          >
            <template #default="{ row }">{{ formatServerTimeLocal(row.jobSubmitTime) }}</template>
          </el-table-column>

          <!-- 开始时间列 -->
          <el-table-column
            prop="jobStartTime"
            label="Start Time"
            class-name="time-cell"
            min-width="155"
            :resizable="true"
            :show-overflow-tooltip="true"
            sortable="custom"
          >
            <template #default="{ row }">{{ formatServerTimeLocal(row.jobStartTime) }}</template>
          </el-table-column>

          <!-- 工作节点列 — 长文本截断 + 悬浮提示完整内容 -->
          <el-table-column
            prop="JobNodeList"
            label="Work Node"
            min-width="300"
            :resizable="true"
          >
            <template #default="{ row }">
              <el-tooltip
                v-if="row.JobNodeList"
                :content="row.JobNodeList"
                placement="top"
                :show-after="300"
              >
                <span class="node-tag node-tag-ellipsis">
                  <i class="fa fa-server node-tag-icon" />
                  {{ row.JobNodeList }}
                </span>
              </el-tooltip>
              <span v-else>-</span>
            </template>
          </el-table-column>

          <!-- 作业类型列 -->
          <el-table-column
            prop="HepJob_JobType"
            label="HepJob_JobType"
            min-width="110"
            :resizable="true"
            :show-overflow-tooltip="true"
          >
            <template #default="{ row }">{{ row.HepJob_JobType || '-' }}</template>
          </el-table-column>

          <!-- 所有者列 -->
          <el-table-column
            prop="owner"
            label="Owner"
            min-width="100"
            :resizable="true"
            :show-overflow-tooltip="true"
          />

          <!-- 实时 CPU% 列 — cpumem 采样族有效才显示（无样本 '—'）；≥95 红 / ≥80 橙 -->
          <el-table-column
            label="CPU%"
            align="right"
            min-width="80"
            :resizable="true"
          >
            <template #default="{ row }">
              <span :class="cpuCellClass(liveRowOf(row))">{{ cpuCellText(liveRowOf(row)) }}</span>
            </template>
          </el-table-column>

          <!-- 实时内存列 — 单位在列头（MB），族有效性同 CPU（cpumem 族） -->
          <el-table-column
            label="Mem (MB)"
            align="right"
            min-width="95"
            :resizable="true"
          >
            <template #default="{ row }">{{ memCellText(liveRowOf(row)) }}</template>
          </el-table-column>

          <!-- 实时连接数列 — net 采样族有效才显示 -->
          <el-table-column
            label="连接数"
            align="right"
            min-width="80"
            :resizable="true"
          >
            <template #default="{ row }">{{ connectionsCellText(liveRowOf(row)) }}</template>
          </el-table-column>

          <!-- 运行时长列 — 调度器 jobStartTime → now，随轮询重渲染刷新 -->
          <el-table-column
            label="运行时长"
            class-name="time-cell"
            min-width="130"
            :resizable="true"
            :show-overflow-tooltip="true"
          >
            <template #default="{ row }">{{ durationOf(row) }}</template>
          </el-table-column>

          <!-- 操作列 — 监视按钮 -->
          <el-table-column
            prop="operation"
            label="Operation"
            align="center"
            min-width="100"
            :resizable="true"
          >
            <template #default="{ row }">
              <div class="operation-buttons">
                <!--
                  监视按钮逻辑（服务健康门 → 监视状态两段判定）:
                  1. 服务列表加载中/加载失败 → checking/unavailable（与「超出范围」区分，
                     不把未完成或失败的检查误导成节点不可采集）
                  2. 非 RUNNING / 无节点 / 节点不在 joblensServices 范围内 → out（禁用）
                  3. jobStatusMap 中没有该 jobId → 加载中（禁用）
                  4. jobStatusMap[jobId]._error === true → 红色（状态查询失败）
                  5. jobStatusMap[jobId].is_monitoring === true → 绿色（调度器命中，作业存活）
                  6. 否则 → 蓝色（可监视）
                  注: 状态来自批量端点 jobs_are_monitoring（不查 ES），
                  is_monitoring 表示调度器当前确认作业存活（非历史授权）。
                -->
                <!-- 服务门：检查中 -->
                <el-button
                  v-if="serviceGateOf(row) === 'checking'"
                  link
                  size="default"
                  class="service-pending-btn"
                  title="Checking service availability..."
                  aria-label="Checking service availability"
                  disabled
                >
                  <el-icon class="is-loading"><Loading /></el-icon>
                </el-button>

                <!-- 服务门：列表不可用（依赖故障，可刷新重试） -->
                <el-button
                  v-else-if="serviceGateOf(row) === 'unavailable'"
                  link
                  size="default"
                  class="service-unavailable-btn"
                  title="Service list unavailable — click Refresh to retry"
                  aria-label="Service list unavailable"
                  disabled
                >
                  <el-icon><Warning /></el-icon>
                </el-button>

                <!-- 服务门：超出监控范围 -->
                <el-button
                  v-else-if="serviceGateOf(row) === 'out'"
                  link
                  size="default"
                  class="disable-monitor-btn"
                  title="Out of monitoring range"
                  aria-label="Out of monitoring range"
                  disabled
                >
                  <el-icon><Monitor /></el-icon>
                </el-button>

                <template v-else>
                  <!-- 查询中... -->
                  <el-button
                    v-if="!jobStatusMap || !jobStatusMap[row.jobId]"
                    link
                    size="default"
                    title="Querying status..."
                    aria-label="Querying status"
                    disabled
                  >
                    <el-icon class="is-loading"><Loading /></el-icon>
                  </el-button>

                  <!-- 查询失败 — 不可操作 -->
                  <el-button
                    v-else-if="jobStatusMap[row.jobId]?._error"
                    link
                    size="default"
                    class="monitor-error-btn"
                    title="Status query failed"
                    aria-label="Status query failed"
                    disabled
                  >
                    <el-icon><CircleClose /></el-icon>
                  </el-button>

                  <!-- 正在监视 — 绿色 -->
                  <el-button
                    v-else-if="jobStatusMap[row.jobId].is_monitoring"
                    link
                    size="default"
                    class="monitor-btn monitor-success"
                    :title="'Monitoring'"
                    aria-label="Monitoring"
                    @click="$emit('monitor', row)"
                  >
                    <el-icon><Monitor /></el-icon>
                  </el-button>

                  <!-- 可监视 — 蓝色 -->
                  <el-button
                    v-else
                    link
                    size="default"
                    class="monitor-btn monitor-primary"
                    title="Start Monitoring"
                    aria-label="Start Monitoring"
                    @click="$emit('monitor', row)"
                  >
                    <el-icon><Monitor /></el-icon>
                  </el-button>
                </template>
              </div>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </div>

    <!-- 分页 — 无数据时隐藏 -->
    <div v-if="total > 0" class="pagination-container">
      <el-pagination
        @size-change="(val: number) => $emit('size-change', val)"
        @current-change="(val: number) => $emit('current-change', val)"
        :current-page="currentPage"
        :page-sizes="pageSizeOptions"
        :page-size="pageSize"
        layout="total, sizes, prev, pager, next, jumper"
        :total="total"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
/**
 * 运行作业表格组件
 * 展示 HTCondor 作业列表，每行含监视按钮
 */
import { computed } from 'vue'
import { Monitor, Loading, CircleClose, Warning } from '@element-plus/icons-vue'
import { formatServerTimeLocal, formatDurationSince } from '@/domain/datetime'
import { getStatusType } from '@/utils/format'
import { PAGE_SIZE_OPTIONS } from '@/utils/constants'
import type { JobLiveRow } from '@/api/joblens'
import { serviceGate, type ServicesState } from './operationGate'
import {
  buildLiveLookup,
  connectionsCellText,
  cpuCellClass,
  cpuCellText,
  findLiveRow,
  memCellText,
} from './runningLiveColumns'

// ---- Props 定义 ----
const props = defineProps<{
  jobList: any[]
  /** running_jobs_live 行数组（页面 30s 轮询），按复合键合并进实时资源列；缺省视为无样本 */
  liveRows?: JobLiveRow[]
  joblensServices: string[]
  /** 服务健康门状态：pending=列表加载中 / ready=就绪 / error=加载失败；缺省 ready（向后兼容） */
  servicesState?: ServicesState
  jobStatusMap: Record<string, any>
  currentPage: number
  pageSize: number
  total: number
  /** 数据加载失败标记：true 时空态展示错误信息与重试按钮 */
  loadError?: boolean
  /** 当前排序状态，用于回显表头箭头 */
  sortBy?: string
  sortOrder?: 'asc' | 'desc'
}>()

// ---- Emits 定义 ----
const emit = defineEmits<{
  monitor: [job: any]
  retry: []
  'size-change': [val: number]
  'current-change': [val: number]
  'sort-change': [payload: { sortBy: string; sortOrder: 'asc' | 'desc' }]
}>()

// ---- 排序 ----
/** el-table default-sort 回显（prop + order） */
const defaultSort = computed(() => {
  const orderMap: Record<string, 'ascending' | 'descending'> = {
    asc: 'ascending',
    desc: 'descending',
  }
  return props.sortBy
    ? { prop: props.sortBy, order: orderMap[props.sortOrder || 'desc'] }
    : { prop: 'jobSubmitTime', order: 'descending' as const }
})

/** 服务节点集合：O(1) 判断某节点是否在监控范围内（替代每行 Array.includes 线性查找） */
const joblensServiceSet = computed(() => new Set(props.joblensServices))

/** live 行复合键索引：liveRows 每次轮询/翻页变化时整表重建，行查找 O(1) */
const liveByKey = computed(() => buildLiveLookup(props.liveRows ?? []))

/** 调度器行对应的 live 行：键名适配在 runningLiveColumns（jobId/_cluster_tag ↔ job_id/cluster_tag） */
function liveRowOf(job: any): JobLiveRow | undefined {
  return findLiveRow(liveByKey.value, job)
}

/** 运行时长单元格：jobStartTime → now；随任意重渲染（含 30s 轮询）刷新 */
function durationOf(job: any): string {
  return formatDurationSince(job.jobStartTime, new Date())
}

/** 服务健康门判定（checking/unavailable/out/pass），见 operationGate.ts */
function serviceGateOf(row: any) {
  return serviceGate(row, props.servicesState ?? 'ready', joblensServiceSet.value, getHostFromNodeList)
}

/** 表头排序变化 → 归一化后上抛父组件（服务端排序） */
function handleSortChange(payload: { prop: string; order: string | null }) {
  // order 为 null 表示取消排序，回退默认
  if (!payload.order) {
    emit('sort-change', { sortBy: 'jobSubmitTime', sortOrder: 'desc' })
    return
  }
  emit('sort-change', {
    sortBy: payload.prop,
    sortOrder: payload.order === 'ascending' ? 'asc' : 'desc',
  })
}

// ---- 常量 ----
/** 分页大小选项（单一事实来源） */
const pageSizeOptions = PAGE_SIZE_OPTIONS

/** 表头样式 — 使用设计令牌，避免硬编码颜色 */
const headerCellStyle = {
  background: 'var(--bg-color)',
  color: 'var(--text-color-primary)',
  fontWeight: 600,
  padding: '12px 0'
}

// ---- 工具函数 ----

/** 从节点列表字符串中提取主机名 */
function getHostFromNodeList(nodeList: string): string {
  if (!nodeList) return ''
  const parts = nodeList.split('@')
  const host = parts.length > 1 ? parts[parts.length - 1] : parts[0]
  return getShortHostname(host)
}

/** 获取主机名短名称（去掉域名） */
function getShortHostname(host: string): string {
  if (!host) return ''
  return host.split('.')[0]
}
</script>

<style scoped>
/* ---- 组件根节点 ----
   flex 列布局：表格区撑满，分页固定底部 */
.running-job-table {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
}

/* ---- 表格外层容器 ----
   居中显示，响应式宽度，撑满剩余高度 */
.table-wrapper {
  display: flex;
  justify-content: center;
  align-items: stretch;
  width: 100%;
  flex: 1;
  min-height: 0;
  margin-bottom: 4px;
  padding: 0 var(--spacing-sm);
  box-sizing: border-box;
}

.table-container {
  width: 100%;
  height: 100%;
  min-height: 0;
  overflow-x: auto;
  border: 1px solid var(--border-color-lighter);
  border-radius: var(--border-radius-lg);
  background: var(--bg-color-card);
  box-shadow: var(--shadow-sm);
}

/* ---- 操作按钮容器 ----
   居中排列 */
.operation-buttons {
  display: flex;
  justify-content: center;
  align-items: center;
  width: 100%;
  height: 100%;
}

/* ---- 监视按钮基础样式 ----
   透明背景 + 圆角 + 过渡动画 */
.monitor-btn {
  font-size: 16px;
  padding: 6px 8px !important;
  border-radius: var(--border-radius-sm) !important;
  transition:
    transform var(--transition-fast),
    background-color var(--transition-fast),
    border-color var(--transition-fast) !important;
  background: transparent !important;
  margin: 0 2px !important;
}

/* 蓝色 — 可监视 */
.monitor-primary {
  color: var(--primary-color) !important;
  border: 1px solid var(--primary-color) !important;
}

/* 绿色 — 正在监视 */
.monitor-success {
  color: var(--color-success) !important;
  border: 1px solid var(--color-success) !important;
}

/* 禁用按钮 */
.disable-monitor-btn {
  font-size: 16px;
  color: var(--text-color-placeholder);
  border: 1px solid var(--border-color-base);
  border-radius: var(--border-radius-sm);
  padding: 6px 8px;
  margin: 0 2px !important;
}

/* 服务门：检查中（中性占位，旋转图标自带进行中语义） */
.service-pending-btn {
  font-size: 16px;
  color: var(--text-color-secondary);
  padding: 6px 8px !important;
  margin: 0 2px !important;
}

/* 服务门：列表不可用（警示色，提示刷新重试而非节点超出范围） */
.service-unavailable-btn {
  font-size: 16px;
  color: var(--color-warning);
  border: 1px solid var(--color-warning);
  border-radius: var(--border-radius-sm);
  padding: 6px 8px;
  margin: 0 2px !important;
}

/* 查询失败按钮 */
.monitor-error-btn {
  font-size: 16px;
  color: var(--color-danger);
  border: 1px solid var(--color-danger);
  border-radius: var(--border-radius-sm);
  padding: 6px 8px;
  margin: 0 2px !important;
}

/* 悬浮效果 */
.monitor-primary:hover {
  background: rgba(24, 144, 255, 0.1) !important;
  transform: translateY(-1px);
}

.monitor-success:hover {
  background: rgba(103, 194, 58, 0.1) !important;
  transform: translateY(-1px);
}

.disable-monitor-btn:hover {
  background: #e6f7ff !important;
  color: var(--text-color-placeholder) !important;
  border-color: var(--text-color-placeholder) !important;
}

/* ---- 实时资源列着色 ----
   CPU% 阈值告警：≥95 红（拥挤）/ ≥80 橙（偏高），族无效（'—'）与低负载不着色 */
.live-cpu-critical {
  color: var(--color-danger);
  font-weight: 600;
}

.live-cpu-warning {
  color: var(--color-warning);
  font-weight: 600;
}

/* ---- 分页容器 ----
   右对齐，上间距，固定不压缩 */
.pagination-container {
  margin-top: var(--spacing-md);
  display: flex;
  justify-content: flex-end;
  flex-shrink: 0;
  padding: 0 var(--spacing-sm);
}

/* ---- 字体系列 ----
   等宽字体用于代码相关列 */
.job-id-cell {
  font-family: 'Fira Code', 'Courier New', monospace;
  font-size: 13px;
  color: var(--primary-color-dark);
}

.time-cell {
  font-family: 'Fira Code', 'Courier New', monospace;
  font-size: 13px;
  color: var(--text-color-regular);
}

/* ---- 节点标签 ----
   等宽字体 + 浅灰背景 */
.node-tag {
  font-family: 'Fira Code', 'Courier New', monospace;
  font-size: 13px;
  color: var(--text-color-regular);
  background: var(--bg-color);
  padding: 4px 8px;
  border-radius: var(--border-radius-sm);
  border: 1px solid var(--border-color-lighter);
}

.node-tag-icon {
  margin-right: var(--spacing-xs);
}

/* ---- 节点标签截断 ----
   超长节点列表单行省略，完整内容由 el-tooltip 展示，
   避免多节点字符串换行撑高整行 */
.node-tag-ellipsis {
  display: inline-block;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  vertical-align: middle;
  box-sizing: border-box;
}

/* ---- 空状态引导文案 ---- */
.empty-hint {
  font-size: var(--font-size-sm);
  color: var(--text-color-secondary);
}

/* Element Plus 表格深度覆盖 */
:deep(.el-table) {
  font-size: var(--font-size-md);
  color: var(--text-color-primary);
  /* min-width 而非 width:100%: 容器足够时表格填满，
     窄屏时表格保持列宽并由 body-wrapper 提供横向滚动，避免列被压缩到不可读 */
  min-width: 100%;
  --el-table-border-color: var(--border-color-lighter);
  --el-table-row-hover-bg-color: #f5f9ff;
}

:deep(.el-table th) {
  background: #f3f7fb !important;
  color: var(--text-color-primary);
  font-weight: 600;
  border-bottom: 1px solid var(--border-color-light);
  padding: 12px 0 !important;
}

:deep(.el-table td) {
  border-bottom: 1px solid var(--border-color-light);
  padding: 12px 0 !important;
  vertical-align: middle !important;
}

/* 窄屏时表格主体出现横向滚动条（配合外层 .table-container 的 overflow-x: auto） */
:deep(.el-table .el-table__body-wrapper) {
  overflow-x: auto;
}

:deep(.el-table .el-table__row) {
  height: auto !important;
  transition: background-color var(--transition-fast);
}

:deep(.el-table .el-table__cell) {
  vertical-align: middle !important;
}

/* ---- 分页器响应式 ----
   窄屏隐藏每页条数与跳页控件，只保留核心翻页 */
@media (max-width: 768px) {
  .table-wrapper {
    padding: 0;
  }

  .pagination-container {
    justify-content: center;
    padding: 0;
  }

  .pagination-container :deep(.el-pagination__sizes),
  .pagination-container :deep(.el-pagination__jump),
  .pagination-container :deep(.el-pagination__total) {
    display: none;
  }
}
</style>
