/**
 * defaultDashboard - 作业详情页默认 Dashboard 配置(v2 多标签)
 *
 * 五标签: Resources(cpu/mem/new_io/net) + GPU + File IO + IO Latency + FS Metadata
 * 当后端 /joblens/dashboards/{uid} 返回 404 或解析失败时使用此配置。
 * 每个 tab 内 grid.y 从 0 开始,避免跨 tab 堆叠导致网格超长。
 */
import type { DashboardConfigV2 } from '@/api/joblens'

export const DEFAULT_DASHBOARD: DashboardConfigV2 = {
  version: 2,
  ioPanelVersion: 1,
  tabs: [
    {
      id: 'tab-resources',
      label: 'Resources',
      panels: [
        {
          id: 'cpu',
          type: 'line',
          title: 'CPU Usage(%)',
          grid: { x: 0, y: 0, w: 6, h: 5 },
          metric: { collector: 'cpumem', output: 'job_cpu' },
          options: { unit: 'percent' },
        },
        {
          id: 'mem',
          type: 'line',
          title: 'Memory Usage',
          grid: { x: 6, y: 0, w: 6, h: 5 },
          metric: { collector: 'cpumem', output: 'job_mem' },
          options: { unit: 'bytes' },
        },
        {
          id: 'io',
          type: 'line',
          title: 'I/O Speed(VFS)',
          grid: { x: 0, y: 5, w: 6, h: 5 },
          metric: { collector: 'new_io_usage', output: 'job_io' },
          options: {
            ioView: 'speed',
            unit: 'bytes_per_sec',
            series: ['read_speed', 'write_speed'],
            negativeSeries: ['write_speed'],
          },
        },
        {
          id: 'net',
          type: 'line',
          title: 'Network Read/Write Speed',
          grid: { x: 6, y: 5, w: 6, h: 5 },
          metric: { collector: 'net', output: 'job_net' },
          options: { unit: 'bytes_per_sec' },
        },
        {
          id: 'io-totals', type: 'table', title: 'IO Total',
          grid: { x: 0, y: 10, w: 6, h: 5 },
          metric: { collector: 'new_io_usage', output: 'job_io' },
          options: { ioView: 'totals', unit: 'bytes', series: ['read_bytes_total', 'write_bytes_total'] },
        },
        {
          id: 'io-iops', type: 'line', title: 'IOPS (System Calls)',
          grid: { x: 6, y: 10, w: 6, h: 5 },
          metric: { collector: 'new_io_usage', output: 'job_io' },
          options: { ioView: 'iops', unit: 'ops_per_sec', series: ['read_iops', 'write_iops'] },
        },
      ],
    },
    {
      id: 'tab-gpu',
      label: 'GPU',
      panels: [
        {
          id: 'gpu',
          type: 'gpu',
          title: 'GPU Monitoring',
          grid: { x: 0, y: 0, w: 12, h: 8 },
          metric: { collector: 'gpu', output: 'job_gpu' },
        },
      ],
    },
    {
      id: 'tab-fileio',
      label: 'File IO',
      panels: [
        {
          id: 'fileio',
          type: 'fileio',
          title: 'File Write and Read',
          grid: { x: 0, y: 0, w: 12, h: 10 },
          metric: { collector: 'new_io_usage', output: 'job_io' },
        },
      ],
    },
    {
      id: 'tab-io-latency',
      label: 'IO Latency',
      panels: [
        {
          id: 'io-latency',
          type: 'ioheat',
          title: 'IO Latency Distribution',
          grid: { x: 0, y: 0, w: 12, h: 9 },
          metric: { collector: 'new_io_usage', output: 'job_io_latency' },
        },
      ],
    },
    {
      id: 'tab-fsmeta',
      label: 'FS Metadata',
      panels: [
        {
          id: 'fsmeta',
          type: 'fsmeta',
          title: 'Filesystem Metadata Operations',
          grid: { x: 0, y: 0, w: 12, h: 12 },
          metric: { collector: 'fs_metadata', output: 'job_fsmeta' },
        },
      ],
    },
  ],
}
