<!--
  MonitorHistoryTable - 监视历史表格组件
  展示用户历史监视记录，支持搜索和客户端分页
  从 Vue2 Options API 迁移，使用 script setup 语法
-->
<template>
  <div>
    <!-- 搜索栏 -->
    <div class="history-search-bar">
      <el-radio-group :model-value="archived" @update:model-value="(val: boolean) => $emit('update:archived', val)">
        <el-radio-button :value="false">Monitored Jobs</el-radio-button>
        <el-radio-button :value="true">Archived</el-radio-button>
      </el-radio-group>
      <el-input
        :model-value="searchText"
        @update:model-value="(val: string) => $emit('update:searchText', val)"
        placeholder="Search by Job ID, Cluster, Owner, Node..."
        clearable
        class="filter-item"
        @clear="$emit('update:searchText', '')"
      >
        <template #prefix>
          <el-icon><Search /></el-icon>
        </template>
      </el-input>
    </div>

    <!-- 表格容器 -->
    <div class="table-wrapper">
      <div class="table-container">
        <el-table
          :data="data"
          border
          class="wide-centered-table"
          :header-cell-style="headerCellStyle"
          :cell-style="{ padding: '12px 0' }"
        >
          <!-- 空状态：区分「无数据」与「加载失败」 -->
          <template #empty>
            <el-empty
              v-if="loadError"
              description="Failed to load monitoring history"
              :image-size="80"
            >
              <el-button type="primary" size="small" @click="$emit('retry')">Retry</el-button>
            </el-empty>
            <el-empty
              v-else
              description="No monitoring history yet"
              :image-size="80"
            >
              <span class="empty-hint">Jobs you monitor will appear here.</span>
            </el-empty>
          </template>

          <!-- Job ID 列 -->
          <el-table-column
            prop="jobId"
            label="Job ID"
            class-name="job-id-cell"
            min-width="120"
            :show-overflow-tooltip="true"
          />

          <!-- 作业开始时间列 -->
          <el-table-column
            prop="startTime"
            label="Job_Start_Time"
            class-name="time-cell"
            min-width="155"
            :show-overflow-tooltip="true"
            sortable
          >
            <template #default="{ row }">{{ formatServerTimeLocal(row.startTime) }}</template>
          </el-table-column>

          <!-- 监视开始时间列 -->
          <el-table-column
            prop="monitorStartTime"
            label="Monitor_Start_Time"
            class-name="time-cell"
            min-width="155"
            :show-overflow-tooltip="true"
            sortable
          >
            <template #default="{ row }">{{ formatServerTimeLocal(row.monitorStartTime) }}</template>
          </el-table-column>

          <!-- 工作节点列 -->
          <el-table-column prop="note" label="Note" min-width="180" :show-overflow-tooltip="true">
            <template #default="{ row }">{{ row.note || '-' }}</template>
          </el-table-column>
          <el-table-column
            prop="nodeIp"
            label="Work_Node"
            min-width="130"
            :show-overflow-tooltip="true"
          />

          <!-- 集群列 -->
          <el-table-column
            prop="cluster_name"
            label="Cluster"
            min-width="160"
            :show-overflow-tooltip="true"
          />

          <!-- 所有者列 -->
          <el-table-column
            prop="owner"
            label="Owner"
            class-name="job-id-cell"
            min-width="100"
            :show-overflow-tooltip="true"
          />

          <!-- 操作列 — 查看详情 -->
          <el-table-column
            prop="operation"
            label="Operation"
            align="center"
            min-width="245"
            :resizable="true"
          >
            <template #default="{ row }">
              <div class="operation-buttons">
                <el-button
                  link
                  size="default"
                  class="view-detail-btn"
                  title="View"
                  aria-label="View job detail"
                  @click="$emit('view-detail', row)"
                >
                  <el-icon><Monitor /></el-icon>
                </el-button>
                <el-button v-if="canEdit" link size="default" :aria-label="`Edit note for ${row.jobId}`" @click="$emit('edit-note', row)">Note</el-button>
                <el-button v-if="canEdit" link size="default" :aria-label="`${archived ? 'Restore' : 'Archive'} ${row.jobId}`" @click="$emit('toggle-archive', row)">
                  {{ archived ? 'Restore' : 'Archive' }}
                </el-button>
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
        :page-sizes="[10, 20, 50, 100]"
        :page-size="pageSize"
        layout="total, sizes, prev, pager, next, jumper"
        :total="total"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
/**
 * 监视历史表格组件
 * 展示用户历史监视记录，支持搜索过滤和客户端分页
 */
import { Search, Monitor } from '@element-plus/icons-vue'
import { formatServerTimeLocal } from '@/domain/datetime'
import type { UserMonitorRecord } from '@/api/joblens'

// ---- Props 定义 ----
defineProps<{
  data: UserMonitorRecord[]
  searchText: string
  currentPage: number
  pageSize: number
  total: number
  archived: boolean
  canEdit: boolean
  /** 数据加载失败标记：true 时空态展示错误信息与重试按钮 */
  loadError?: boolean
}>()

// ---- Emits 定义 ----
defineEmits<{
  'view-detail': [row: UserMonitorRecord]
  'edit-note': [row: UserMonitorRecord]
  'toggle-archive': [row: UserMonitorRecord]
  'update:archived': [val: boolean]
  'size-change': [val: number]
  'current-change': [val: number]
  'update:searchText': [val: string]
  retry: []
}>()

// ---- 常量 ----
/** 表头样式 — 使用设计令牌，避免硬编码颜色 */
const headerCellStyle = {
  background: 'var(--bg-color)',
  color: 'var(--text-color-primary)',
  fontWeight: 600,
  padding: '12px 0'
}
</script>

<style scoped>
/* ---- 搜索栏 ----
   右对齐，底部间距 */
.history-search-bar {
  display: flex;
  justify-content: space-between;
  gap: 16px;
  flex-wrap: wrap;
  padding: 0 20px;
  margin-bottom: var(--spacing-md);
}

.history-search-bar .filter-item {
  width: 320px;
}

/* ---- 表格外层容器 ----
   居中显示，响应式宽度 */
.table-wrapper {
  display: flex;
  justify-content: center;
  align-items: flex-start;
  width: 100%;
  margin-bottom: 4px;
  padding: 0 20px;
  box-sizing: border-box;
}

.table-container {
  width: 100%;
  max-height: 620px;
  overflow-x: auto;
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

/* ---- 查看详情按钮 ----
   主色描边，与全局设计令牌保持一致 */
.view-detail-btn {
  font-size: 16px;
  color: var(--primary-color) !important;
  border: 1px solid var(--primary-color) !important;
  border-radius: var(--border-radius-sm);
  padding: 6px 8px;
  margin: 0 2px !important;
}

/* ---- 空状态引导文案 ---- */
.empty-hint {
  font-size: var(--font-size-sm);
  color: var(--text-color-secondary);
}

/* ---- 分页容器 ----
   右对齐，上间距 */
.pagination-container {
  margin-top: 12px;
  display: flex;
  justify-content: flex-end;
}

/* ---- 字体系列 ----
   等宽字体用于代码相关列 */
.job-id-cell {
  font-family: 'Fira Code', 'Courier New', monospace;
  font-size: 13px;
  color: #0958d9;
}

.time-cell {
  font-family: 'Fira Code', 'Courier New', monospace;
  font-size: 13px;
  color: var(--text-color-regular);
}

/* ---- Element Plus 表格深度覆盖 ----
   确保所有单元格垂直居中，边框统一；文本列保持左对齐便于扫读 */
:deep(.el-table) {
  font-size: var(--font-size-md);
  color: var(--text-color-primary);
  /* 同 RunningJobTable: min-width 保证窄屏下列宽不被压缩，由 body-wrapper 滚动 */
  min-width: 100%;
}

:deep(.el-table th) {
  background: var(--bg-color);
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

/* 窄屏时表格主体横向滚动 */
:deep(.el-table .el-table__body-wrapper) {
  overflow-x: auto;
}

:deep(.el-table .el-table__row) {
  height: auto !important;
}

:deep(.el-table .el-table__cell) {
  vertical-align: middle !important;
}

/* ---- 分页器响应式 ----
   窄屏隐藏每页条数与跳页控件 */
@media (max-width: 768px) {
  .pagination-container :deep(.el-pagination__sizes),
  .pagination-container :deep(.el-pagination__jump),
  .pagination-container :deep(.el-pagination__total) {
    display: none;
  }
}
</style>
