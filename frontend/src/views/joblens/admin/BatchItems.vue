<template>
  <el-table :data="items" size="small" empty-text="暂无批次条目">
    <el-table-column prop="job_id" label="作业 / 步骤" min-width="125"><template #default="{ row }"><div>{{ row.job_id }}</div><small v-if="row.step_id">步骤 {{ row.step_id }}</small></template></el-table-column>
    <el-table-column prop="hostname" label="节点" min-width="160" />
    <el-table-column label="采集器" min-width="135"><template #default="{ row }">{{ row.collectors.join('、') || '无' }}</template></el-table-column>
    <el-table-column label="状态" min-width="145"><template #default="{ row }">{{ statusLabel(row.status) }}</template></el-table-column>
    <el-table-column prop="message" label="说明" min-width="200" />
    <el-table-column label="注册 / 样本时间" min-width="185"><template #default="{ row }">
      <div>注册：{{ time(row.registered_at) }}</div>
      <div>样本：{{ time(row.sampled_at) }}</div>
      <div v-if="row.deadline">截止：{{ time(row.deadline) }}</div>
    </template></el-table-column>
  </el-table>
</template>

<script setup lang="ts">
import type { BatchItem } from '@/api/admin'
import { statusLabel } from '@/domain/adminOverview'
defineProps<{ items: BatchItem[] }>()
function time(value: string | undefined) { return value ? new Date(value).toLocaleString('zh-CN') : '尚无记录' }
</script>
