<template>
  <!--
    JobsTablePanel - 运行中作业实时表（方案 v4.1 Task 8；task-5 有界滚动；Task2 组维度）
    rows 为 running_jobs_live 行数组；列值族有效性（采样时间缺失 → '—'，
    实测 0 → 0）在 jobsTableRows.ts 纯函数中落地（Mem 列显式 MiB，最多 2 位小数）；
    无监视操作列。row-key 用 jobKey 复合键 (cluster_tag, job_id)，双 tag 同 jobid
    不冲突。max-height=500：多行表内部纵向有界滚动，少行时高度自适应内容。

    组维度（Task2）：groupColumnLabel 与 group 列值共用同一所选维度
    （panelDispatch 传入 groupDimension/groupLabel；legacy 标「组（旧版兼容）」、
    未加载为中性 Group、新模式为维度 label），值域规则在 jobsTableRows/groupCell。
    final-fix I-1：元数据存在但无可用维度（groupUnavailable）时表头显式
    「组维度元数据不可用」、组列整列「—」，不静默回退旧 group 混合新元数据。
  -->
  <el-table :data="rowModels" row-key="key" size="small" :max-height="500" empty-text="暂无运行中作业">
    <el-table-column prop="jobId" label="Job ID" min-width="110" show-overflow-tooltip />
    <el-table-column prop="owner" label="Owner" min-width="90" show-overflow-tooltip />
    <el-table-column prop="jobType" label="Type" min-width="100" show-overflow-tooltip />
    <el-table-column prop="group" :label="groupColumnLabel" min-width="100" show-overflow-tooltip />
    <el-table-column prop="host" label="Host" min-width="110" show-overflow-tooltip />
    <el-table-column prop="startTime" label="开始时间" min-width="160" />
    <el-table-column prop="cpu" label="CPU%" width="90" align="right" />
    <el-table-column prop="mem" label="Mem" width="110" align="right" />
    <el-table-column prop="connections" label="连接" width="80" align="right" />
    <el-table-column prop="duration" label="时长" width="110" align="right" />
  </el-table>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type { GroupDimensionId, JobLiveRow } from '@/api/joblens'

import { buildJobsTableRows } from './jobsTableRows'

const props = defineProps<{
  rows?: JobLiveRow[]
  /** 所选组维度（Task2）：有值时 group 列取 scheduler_groups 所选字段 */
  groupDimension?: GroupDimensionId | null
  /** 组列表头文案：维度 label /「组（旧版兼容）」/ 不可用文案 / null → 中性 Group */
  groupLabel?: string | null
  /** 元数据存在但无可用维度（final-fix I-1）：group 列整列 '—'，不回退旧 group */
  groupUnavailable?: boolean
}>()

// 行视图模型含族有效性与时长换算；页面每 30s 轮询传入新 rows 数组，
// 此处重新以当前时间取 now，时长随之刷新（无独立定时器）
const rowModels = computed(() =>
  buildJobsTableRows(props.rows ?? [], new Date(), props.groupDimension ?? null, props.groupUnavailable ?? false))

const groupColumnLabel = computed(() => props.groupLabel ?? 'Group')
</script>
