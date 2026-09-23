<template>
  <section class="rankings" aria-label="当前筛选作业资源排名">
    <article v-for="ranking in rankings" :key="ranking.metric" class="ranking">
      <h3>{{ ranking.title }}</h3>
      <p class="caption">{{ ranking.description }}</p>
      <ol v-if="ranking.jobs.length">
        <li v-for="job in ranking.jobs" :key="job.key">
          <router-link :to="observationRoute(job)">{{ job.job_id }} <small>{{ job.owner }}</small></router-link>
          <span>{{ ranking.metric === 'cpu_cores' ? formatCapacity(job.metrics.cpu_cores) + ' 核' : formatBytes(job.metrics[ranking.metric]) + (ranking.metric === 'io_bytes_per_second' ? '/s' : '') }}</span>
          <div class="bar" :style="{ width: `${barWidth(job, ranking.jobs, ranking.metric)}%` }" aria-hidden="true" />
        </li>
      </ol>
      <el-empty v-else description="暂无已采样作业" :image-size="45" />
    </article>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { AdminJob } from '@/api/admin'
import { formatBytes, formatCapacity, observationRoute, topJobs } from '@/domain/adminOverview'

const props = defineProps<{ jobs: AdminJob[] }>()
const rankings = computed(() => [
  { metric: 'cpu_cores' as const, title: 'CPU 前 10', description: '已采样作业使用的 CPU 核数', jobs: topJobs(props.jobs, 'cpu_cores') },
  { metric: 'rss_bytes' as const, title: 'RSS 前 10', description: '已采样作业驻留内存', jobs: topJobs(props.jobs, 'rss_bytes') },
  { metric: 'io_bytes_per_second' as const, title: 'I/O 前 10', description: '已采样作业读写速率', jobs: topJobs(props.jobs, 'io_bytes_per_second') },
])
function barWidth(job: AdminJob, jobs: AdminJob[], metric: keyof AdminJob['metrics']): number {
  const max = jobs[0]?.metrics[metric] ?? 0
  return max > 0 ? (job.metrics[metric] ?? 0) / max * 100 : 0
}
</script>

<style scoped>
.rankings { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 16px; }
.ranking { background: white; border: 1px solid var(--el-border-color-lighter); padding: 18px; border-radius: 10px; }
h3 { margin: 0; font-size: 16px; }
.caption { color: var(--el-text-color-secondary); font-size: 12px; margin: 8px 0 14px; }
ol { margin: 0; padding-left: 22px; }
li { position: relative; padding: 8px 0; font-size: 13px; }
li a { color: var(--el-color-primary); text-decoration: none; }
li span { float: right; margin-left: 8px; font-variant-numeric: tabular-nums; }
small { color: var(--el-text-color-secondary); }
.bar { height: 3px; margin-top: 5px; background: var(--el-color-primary-light-5); border-radius: 3px; }
@media (max-width: 1000px) { .rankings { grid-template-columns: 1fr; } }
</style>
