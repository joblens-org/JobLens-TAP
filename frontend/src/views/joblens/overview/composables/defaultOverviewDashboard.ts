/**
 * DEFAULT_OVERVIEW_DASHBOARD - 集群总览页默认布局（方案 v4.1 Task 7）。
 *
 * 与 useClusterOverview 的数据源对齐：
 * - type 'jobtype'/'distribution'/'jobs' 为总览页专用面板（overview panelRegistry 分发），
 *   metric.collector 标注数据源域：overview=cluster_overview 分布、live=running_jobs_live；
 * - 六个 ts 面板复用 detail 的 'line' 类型，options.groupBy 标注聚合模式
 *   （与 useClusterOverview.ts 的 TS_PANEL_SPECS 一致）；
 * - 总览页用只读 GridStack 渲染此配置，不做 detail 页的 section 轮询反推。
 */
import type { DashboardConfigV2 } from '@/api/joblens'

export const DEFAULT_OVERVIEW_DASHBOARD: DashboardConfigV2 = {
  version: 2,
  ioPanelVersion: 1,
  tabs: [
    {
      id: 'tab-overview',
      label: '总览',
      panels: [
        {
          id: 'jobtype',
          type: 'jobtype',
          title: '作业类型分布',
          grid: { x: 0, y: 0, w: 12, h: 3 },
          metric: { collector: 'overview', output: 'by_job_type' },
        },
        {
          id: 'dist_host',
          type: 'distribution',
          title: '主机分布 Top20',
          grid: { x: 0, y: 3, w: 6, h: 5 },
          metric: { collector: 'overview', output: 'by_host' },
        },
        {
          id: 'dist_group',
          type: 'distribution',
          title: '用户组分布 Top20',
          grid: { x: 6, y: 3, w: 6, h: 5 },
          metric: { collector: 'overview', output: 'by_group' },
        },
        {
          id: 'ts_cpu',
          type: 'line',
          title: '集群 CPU 总用量 (%)',
          grid: { x: 0, y: 8, w: 6, h: 5 },
          metric: { collector: 'cpumem', output: 'cpu_percent' },
          options: { groupBy: 'none', unit: 'percent' },
        },
        {
          id: 'ts_mem',
          type: 'line',
          title: '集群内存总用量 (MiB)',
          grid: { x: 6, y: 8, w: 6, h: 5 },
          metric: { collector: 'cpumem', output: 'mem_mb' },
          options: { groupBy: 'none', unit: 'MiB' },
        },
        {
          id: 'ts_conn',
          type: 'line',
          title: '集群连接总数',
          grid: { x: 0, y: 13, w: 6, h: 5 },
          metric: { collector: 'net', output: 'connections' },
          options: { groupBy: 'none' },
        },
        {
          id: 'ts_cpu_by_host',
          type: 'line',
          title: '主机 CPU 用量 (%)',
          grid: { x: 6, y: 13, w: 6, h: 5 },
          metric: { collector: 'cpumem', output: 'cpu_percent' },
          options: { groupBy: 'host', unit: 'percent' },
        },
        {
          id: 'ts_gpu_util',
          type: 'line',
          title: 'GPU 利用率 (%)',
          grid: { x: 0, y: 18, w: 6, h: 5 },
          metric: { collector: 'gpu', output: 'gpu_util' },
          options: { groupBy: 'none', unit: 'percent' },
        },
        {
          id: 'ts_gpu_mem',
          type: 'line',
          title: 'GPU 显存占用 (MiB)',
          grid: { x: 6, y: 18, w: 6, h: 5 },
          metric: { collector: 'gpu', output: 'mem_mb' },
          options: { groupBy: 'none', unit: 'MiB' },
        },
        {
          id: 'jobs_table',
          type: 'jobs',
          title: '运行中作业',
          grid: { x: 0, y: 23, w: 12, h: 10 },
          metric: { collector: 'live', output: 'jobs' },
        },
      ],
    },
  ],
}
