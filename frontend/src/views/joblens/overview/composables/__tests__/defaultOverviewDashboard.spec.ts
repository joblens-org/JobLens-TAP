import { describe, expect, it } from 'vitest'

import { DEFAULT_OVERVIEW_DASHBOARD } from '../defaultOverviewDashboard'

/**
 * 默认布局契约：面板 id/type/metric 与方案 v4.1 Task 7 brief 一致——
 * jobtype 卡、dist_host、dist_group、六个 ts 面板、jobs_table（type 'jobs'）。
 * ts 面板的 metric.collector/output 与 useClusterOverview 的数据源对齐：
 *   ts_cpu(cpumem cpu_percent) ts_mem(cpumem mem_mb) ts_conn(net connections)
 *   ts_cpu_by_host(cpumem/host cpu_percent) ts_gpu_util(gpu gpu_util) ts_gpu_mem(gpu mem_mb)
 */
const EXPECTED_PANELS: Array<{
  id: string
  type: string
  collector?: string
  output?: string
  groupBy?: 'none' | 'host'
}> = [
  { id: 'jobtype', type: 'jobtype', collector: 'overview', output: 'by_job_type' },
  { id: 'dist_host', type: 'distribution', collector: 'overview', output: 'by_host' },
  { id: 'dist_group', type: 'distribution', collector: 'overview', output: 'by_group' },
  { id: 'ts_cpu', type: 'line', collector: 'cpumem', output: 'cpu_percent', groupBy: 'none' },
  { id: 'ts_mem', type: 'line', collector: 'cpumem', output: 'mem_mb', groupBy: 'none' },
  { id: 'ts_conn', type: 'line', collector: 'net', output: 'connections', groupBy: 'none' },
  { id: 'ts_cpu_by_host', type: 'line', collector: 'cpumem', output: 'cpu_percent', groupBy: 'host' },
  { id: 'ts_gpu_util', type: 'line', collector: 'gpu', output: 'gpu_util', groupBy: 'none' },
  { id: 'ts_gpu_mem', type: 'line', collector: 'gpu', output: 'mem_mb', groupBy: 'none' },
  { id: 'jobs_table', type: 'jobs', collector: 'live', output: 'jobs' },
]

describe('DEFAULT_OVERVIEW_DASHBOARD', () => {
  it('是 v2 单 tab 配置，面板 id/type/metric 与 brief 一致且顺序稳定', () => {
    expect(DEFAULT_OVERVIEW_DASHBOARD.version).toBe(2)
    expect(DEFAULT_OVERVIEW_DASHBOARD.ioPanelVersion).toBe(1)
    expect(DEFAULT_OVERVIEW_DASHBOARD.tabs).toHaveLength(1)

    const panels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels
    expect(panels.map(p => p.id)).toEqual(EXPECTED_PANELS.map(p => p.id))
    for (const expected of EXPECTED_PANELS) {
      const panel = panels.find(p => p.id === expected.id)
      expect(panel, `面板 ${expected.id} 存在`).toBeDefined()
      expect(panel?.type).toBe(expected.type)
      if (expected.output) expect(panel?.metric.output).toBe(expected.output)
      if (expected.collector) expect(panel?.metric.collector).toBe(expected.collector)
      if (expected.groupBy) {
        expect(panel?.options?.groupBy).toBe(expected.groupBy)
      }
    }
  })

  it('grid 布局合理：不越 12 列、两两不重叠、无负坐标', () => {
    const panels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels
    for (const p of panels) {
      expect(p.grid.w).toBeLessThanOrEqual(12)
      expect(p.grid.x).toBeGreaterThanOrEqual(0)
      expect(p.grid.y).toBeGreaterThanOrEqual(0)
      expect(p.grid.h).toBeGreaterThan(0)
    }
    for (let i = 0; i < panels.length; i++) {
      for (let j = i + 1; j < panels.length; j++) {
        const a = panels[i].grid
        const b = panels[j].grid
        const overlaps = a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h
        expect(overlaps, `${panels[i].id} 与 ${panels[j].id} 重叠`).toBe(false)
      }
    }
  })

  it('每个面板都有非空中文标题', () => {
    for (const panel of DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels) {
      expect(panel.title.trim().length).toBeGreaterThan(0)
    }
  })
})
