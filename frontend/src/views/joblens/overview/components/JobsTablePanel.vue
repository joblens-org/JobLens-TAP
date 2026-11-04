<template>
  <!--
    JobsTablePanel - 运行中作业实时表（方案 v4.1 Task 8；task-5 有界滚动）
    rows 为 running_jobs_live 行数组；列值族有效性（采样时间缺失 → '—'，
    实测 0 → 0）在 jobsTableRows.ts 纯函数中落地（Mem 列显式 MiB，最多 2 位小数）；
    无监视操作列。row-key 用 jobKey 复合键 (cluster_tag, job_id)，双 tag 同 jobid
    不冲突。max-height=500：多行表内部纵向有界滚动，少行时高度自适应内容。
  -->
  <el-table :data="rowModels" row-key="key" size="small" :max-height="500" empty-text="暂无运行中作业">
    <el-table-column prop="jobId" label="Job ID" min-width="110" show-overflow-tooltip />
    <el-table-column prop="owner" label="Owner" min-width="90" show-overflow-tooltip />
    <el-table-column prop="jobType" label="Type" min-width="100" show-overflow-tooltip />
    <el-table-column prop="group" label="Group" min-width="100" show-overflow-tooltip />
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

import type { JobLiveRow } from '@/api/joblens'

import { buildJobsTableRows } from './jobsTableRows'

const props = defineProps<{
  rows?: JobLiveRow[]
}>()

// 行视图模型含族有效性与时长换算；页面每 30s 轮询传入新 rows 数组，
// 此处重新以当前时间取 now，时长随之刷新（无独立定时器）
const rowModels = computed(() => buildJobsTableRows(props.rows ?? [], new Date()))
</script>
