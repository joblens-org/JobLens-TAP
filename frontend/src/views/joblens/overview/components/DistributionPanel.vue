<template>
  <!--
    DistributionPanel - 总览分布面板（水平条形，方案 v4.1 Task 8）
    data 为 cluster_overview 的 NameCount[]（count 降序 top20）；
    空数据渲染 .overview-empty 骨架，不渲染空图。
  -->
  <div v-if="!hasData" class="overview-empty" />
  <EchartsLine v-else :option="chartOption" height="100%" />
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type { NameCount } from '@/api/joblens'
import EchartsLine from '@/components/EchartsLine.vue'

import { buildDistributionOption } from './distributionOption'
import './overviewPanel.css'

const props = defineProps<{
  data?: NameCount[]
}>()

const hasData = computed(() => (props.data?.length ?? 0) > 0)
const chartOption = computed(() => buildDistributionOption(props.data ?? []))
</script>
