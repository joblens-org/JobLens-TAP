<template>
  <!--
    JobsTablePanel - 运行中作业实时表（方案 v4.1 Task 8；task-5 有界滚动；Task2 组维度；
    2026-11 R1/R2/R3）
    rows 为 running_jobs_live 行数组；列值族有效性（采样时间缺失 → '—'，
    实测 0 → 0）在 jobsTableRows.ts 纯函数中落地；无监视操作列。row-key 用
    jobKey 复合键 (cluster_tag, job_id)，双 tag 同 jobid 不冲突。
    max-height=500：多行表内部纵向有界滚动，少行时高度自适应内容。

    组维度（Task2）：groupColumnLabel 与 group 列值共用同一所选维度
    （panelDispatch 传入 groupDimension/groupLabel；legacy 标「组（旧版兼容）」、
    未加载为中性 Group、新模式为维度 label），值域规则在 jobsTableRows/groupCell。
    final-fix I-1：元数据存在但无可用维度（groupUnavailable）时表头显式
    「组维度元数据不可用」、组列整列「—」，不静默回退旧 group 混合新元数据。

    R1 排序/筛选：仅基础文本列提供本地排序（Job ID 数值感知、其余字符串序），
    cpu/mem/峰值/时长列刻意不提供排序（决策 2026-11）。筛选条按 Owner（模糊）/
    组（精确）/ 类型（精确）做客户端过滤——适用管理员查看指定用户或指定组；
    过滤只作用于本表已下发的行（后端超 500 按开始时间截断），不是全集群口径。

    R2 CPU/内存：CPU 1 位小数 + 按数值分档着色（数字保留，颜色不是唯一信号）；
    「最近内存」附申请内存占比条（memRequest 缺失时不画，不用假分母）；
    「峰值内存」独立列（自作业开始的 max 聚合，最近样本 '—' 时仍可能有值）。

    R3 详情入口：Job ID 渲染为链接，新标签页打开 /joblens/detail
    （与作业列表页 getJobDetail 同参数口径：jobid + cluster_name + tgt_username
    + real_group（仅 legacy HepJob_RealGroup 非空时携带，组维度值不作 user_groups））。
  -->
  <div class="jobs-table-panel">
    <div class="jobs-filter-bar">
      <el-input
        v-model="ownerFilter"
        class="jobs-filter-owner"
        placeholder="按用户筛选（模糊）"
        aria-label="按用户筛选"
        clearable
        :prefix-icon="Search"
      />
      <el-select
        v-model="groupFilter"
        class="jobs-filter-select"
        placeholder="按组筛选"
        aria-label="按组筛选"
        clearable
        filterable
      >
        <el-option v-for="item in groupOptions" :key="item" :label="item" :value="item" />
      </el-select>
      <el-select
        v-model="typeFilter"
        class="jobs-filter-select"
        placeholder="按类型筛选"
        aria-label="按类型筛选"
        clearable
        filterable
      >
        <el-option v-for="item in typeOptions" :key="item" :label="item" :value="item" />
      </el-select>
      <span class="jobs-filter-count">{{ filteredRows.length }} / {{ rowModels.length }} 行</span>
    </div>
    <el-table
      :data="filteredRows"
      row-key="key"
      size="small"
      :max-height="500"
      empty-text="暂无运行中作业"
    >
      <el-table-column label="Job ID" min-width="120" sortable :sort-method="sortByJobId">
        <template #default="{ row }">
          <a class="job-id-link" :href="detailHref(row)" target="_blank" rel="noopener">{{ row.jobId }}</a>
        </template>
      </el-table-column>
      <el-table-column prop="owner" label="Owner" min-width="90" sortable show-overflow-tooltip />
      <el-table-column prop="jobType" label="Type" min-width="100" sortable show-overflow-tooltip />
      <el-table-column prop="group" :label="groupColumnLabel" min-width="100" sortable show-overflow-tooltip />
      <el-table-column prop="host" label="Host" min-width="110" sortable show-overflow-tooltip />
      <el-table-column prop="startTime" label="开始时间" min-width="150" sortable />
      <el-table-column label="CPU%" width="90" align="right">
        <template #default="{ row }">
          <span class="cpu-cell" :class="cpuTone(row.cpuNum)">{{ row.cpu }}</span>
        </template>
      </el-table-column>
      <el-table-column label="最近内存" min-width="170">
        <template #default="{ row }">
          <div v-if="row.memRequest > 0 && row.mem !== '—'" class="mem-cell">
            <span class="mem-text">{{ row.mem }} / {{ formatMiB(row.memRequest) }}</span>
            <span
              class="mem-bar"
              role="img"
              :aria-label="`申请内存 ${formatMiB(row.memRequest)}，当前占 ${memPercent(row)}%`"
            >
              <span class="mem-bar-fill" :class="{ 'mem-bar-fill--over': memPercent(row) >= 100 }" :style="{ width: `${Math.min(memPercent(row), 100)}%` }" />
            </span>
          </div>
          <span v-else>{{ row.mem }}</span>
        </template>
      </el-table-column>
      <el-table-column label="峰值内存" min-width="110" align="right">
        <template #default="{ row }">
          <span :title="row.memPeak === '—' ? '无峰值数据（未采集或无开始时间）' : '自作业开始以来的最大内存'">{{ row.memPeak }}</span>
        </template>
      </el-table-column>
      <el-table-column prop="connections" label="连接" width="80" align="right" />
      <el-table-column prop="duration" label="时长" width="110" align="right" />
    </el-table>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { Search } from '@element-plus/icons-vue'

import type { GroupDimensionId, JobLiveRow } from '@/api/joblens'
import { jobKey } from '@/api/joblens'

import { buildJobsTableRows, EMPTY_CELL, formatMiB } from './jobsTableRows'

const props = defineProps<{
  rows?: JobLiveRow[]
  /** 所选组维度（Task2）：有值时 group 列取 scheduler_groups 所选字段 */
  groupDimension?: GroupDimensionId | null
  /** 组列表头文案：维度 label /「组（旧版兼容）」/ 不可用文案 / null → 中性 Group */
  groupLabel?: string | null
  /** 元数据存在但无可用维度（final-fix I-1）：group 列整列 '—'，不回退旧 group */
  groupUnavailable?: boolean
  /** 当前逻辑集群名（R3）：Job ID 跳详情页的 cluster_name 参数 */
  clusterName?: string
}>()

// 行视图模型含族有效性与时长换算；页面每 30s 轮询传入新 rows 数组，
// 此处重新以当前时间取 now，时长随之刷新（无独立定时器）
const rowModels = computed(() =>
  buildJobsTableRows(props.rows ?? [], new Date(), props.groupDimension ?? null, props.groupUnavailable ?? false))

const groupColumnLabel = computed(() => props.groupLabel ?? 'Group')

// ---- R1 筛选：Owner 模糊 / 组与类型精确，全部客户端（表内 ≤500 行）----
const ownerFilter = ref('')
const groupFilter = ref('')
const typeFilter = ref('')

function nonDashDistinct(values: string[]): string[] {
  return [...new Set(values.filter(value => value !== EMPTY_CELL))].sort((a, b) => a.localeCompare(b))
}

const groupOptions = computed(() => nonDashDistinct(rowModels.value.map(row => row.group)))
const typeOptions = computed(() => nonDashDistinct(rowModels.value.map(row => row.jobType)))

const filteredRows = computed(() => {
  const owner = ownerFilter.value.trim().toLowerCase()
  const group = groupFilter.value
  const type = typeFilter.value
  if (!owner && !group && !type) return rowModels.value
  return rowModels.value.filter((row) => {
    if (owner && !row.owner.toLowerCase().includes(owner)) return false
    if (group && row.group !== group) return false
    if (type && row.jobType !== type) return false
    return true
  })
})

// ---- R1 排序：Job ID 数值感知（cluster.proc 两段数值序，字符串序会把 10.0 排在 9.0 前）----
function sortByJobId(a: { jobId: string }, b: { jobId: string }): number {
  const parse = (value: string) => value.split('.').map(part => Number.parseFloat(part) || 0)
  const left = parse(a.jobId)
  const right = parse(b.jobId)
  for (let i = 0; i < Math.max(left.length, right.length); i += 1) {
    const diff = (left[i] ?? 0) - (right[i] ?? 0)
    if (diff !== 0) return diff
  }
  return a.jobId.localeCompare(b.jobId)
}

// ---- R2 CPU 分档着色：数字始终保留，颜色只是强化（不是唯一信号）----
function cpuTone(percent: number): string {
  if (percent >= 100) return 'cpu-cell--critical'
  if (percent >= 50) return 'cpu-cell--high'
  if (percent >= 10) return 'cpu-cell--mid'
  return 'cpu-cell--low'
}

/** 申请内存占比（%）；分母缺失由模板保证不进来，此处只做除法与舍入 */
function memPercent(row: { memNum: number, memRequest: number }): number {
  if (row.memRequest <= 0) return 0
  return Math.round((row.memNum / row.memRequest) * 1000) / 10
}

// ---- R3 详情链接：与作业列表页 getJobDetail 同参数口径，新标签页打开 ----
// real_group 必须取原始行的 legacy group（HepJob_RealGroup，作 user_groups 授权用）；
// VM.group 是组维度展示值（可能是计费组 AcctGroup），不是用户组，不得混入。
const rawByKey = computed(() => {
  const map = new Map<string, JobLiveRow>()
  for (const row of props.rows ?? []) map.set(jobKey(row), row)
  return map
})

function detailHref(row: { key: string, jobId: string, owner: string }): string {
  const params = new URLSearchParams({ jobid: row.jobId })
  if (props.clusterName) params.set('cluster_name', props.clusterName)
  if (row.owner && row.owner !== EMPTY_CELL) params.set('tgt_username', row.owner)
  const realGroup = (rawByKey.value.get(row.key)?.group ?? '').trim()
  if (realGroup) params.set('real_group', realGroup)
  return `/joblens/detail?${params.toString()}`
}
</script>

<style scoped>
.jobs-table-panel {
  width: 100%;
}

/* ---- 筛选条：单行排布，窄屏换行；计数文字自明当前过滤范围 ---- */
.jobs-filter-bar {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm, 8px);
  flex-wrap: wrap;
  margin-bottom: var(--spacing-sm, 8px);
}

.jobs-filter-owner {
  width: 180px;
}

.jobs-filter-select {
  width: 160px;
}

.jobs-filter-count {
  color: var(--text-color-secondary, #606266);
  font-size: var(--font-size-sm, 12px);
  margin-left: auto;
  font-variant-numeric: tabular-nums;
}

/* ---- Job ID 链接：语义 <a>（中键/右键均可），主题色下划线仅在 hover 出现 ---- */
.job-id-link {
  color: var(--primary-color, #409eff);
  text-decoration: none;
  font-variant-numeric: tabular-nums;
}

.job-id-link:hover {
  text-decoration: underline;
}

/* ---- CPU 分档色（数字保留，色档只是强化；--color-* 主题变量） ---- */
.cpu-cell {
  font-variant-numeric: tabular-nums;
}

.cpu-cell--low {
  color: var(--text-color-regular, #606266);
}

.cpu-cell--mid {
  color: var(--color-success, #67c23a);
}

.cpu-cell--high {
  color: var(--color-warning, #e6a23c);
  font-weight: 600;
}

.cpu-cell--critical {
  color: var(--color-danger, #f56c6c);
  font-weight: 600;
}

/* ---- 最近内存：数值 + 申请内存占比条（分母缺失不画，无假分母） ---- */
.mem-cell {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}

.mem-text {
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.mem-bar {
  display: block;
  height: 4px;
  border-radius: 2px;
  background: var(--border-color-light, #e4e7ed);
  overflow: hidden;
}

.mem-bar-fill {
  display: block;
  height: 100%;
  border-radius: 2px;
  background: var(--primary-color, #409eff);
}

.mem-bar-fill--over {
  background: var(--color-danger, #f56c6c);
}
</style>
