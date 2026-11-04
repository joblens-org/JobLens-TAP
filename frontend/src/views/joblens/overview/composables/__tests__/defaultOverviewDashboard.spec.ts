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

  it('grid 布局合理：不越 12 列、同行面板 x 区间不交叠、无负坐标（task-5：y 为行元数据）', () => {
    const panels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels
    for (const p of panels) {
      expect(p.grid.w).toBeLessThanOrEqual(12)
      expect(p.grid.x).toBeGreaterThanOrEqual(0)
      expect(p.grid.y).toBeGreaterThanOrEqual(0)
      expect(p.grid.h).toBeGreaterThan(0)
    }
    // overview 只读网格按 w 做 grid-column span、按 y 分行渲染：同一行的面板
    // x 区间不得交叠（覆盖半幅左右配对），不同行允许 y 相同与否不再构成约束
    for (let i = 0; i < panels.length; i++) {
      for (let j = i + 1; j < panels.length; j++) {
        const a = panels[i].grid
        const b = panels[j].grid
        if (a.y !== b.y) continue
        const overlapsX = a.x < b.x + b.w && b.x < a.x + a.w
        expect(overlapsX, `同一行中 ${panels[i].id} 与 ${panels[j].id} 的 x 区间交叠`).toBe(false)
      }
    }
  })

  it('每个面板都有非空中文标题', () => {
    for (const panel of DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels) {
      expect(panel.title.trim().length).toBeGreaterThan(0)
    }
  })

  it('布局行为化（task-5）：通栏面板 w=12、时序/分布两两同行 w=6、数组顺序即阅读顺序', () => {
    const panels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels
    const byId = (id: string) => panels.find(p => p.id === id)!

    // 通栏：jobtype 卡与作业表占满 12 列（mobile 单列 / desktop 全宽）
    for (const id of ['jobtype', 'jobs_table']) {
      expect(byId(id).grid.w, `${id} 通栏 w=12`).toBe(12)
    }

    // 两列配对：dist/ts 面板左右各占半幅（w=6）且同行（y 相同）——桌面 1280 两列保持
    const pairs: Array<[string, string]> = [
      ['dist_host', 'dist_group'],
      ['ts_cpu', 'ts_mem'],
      ['ts_conn', 'ts_cpu_by_host'],
      ['ts_gpu_util', 'ts_gpu_mem'],
    ]
    for (const [left, right] of pairs) {
      expect(byId(left).grid.w, `${left} 半幅 w=6`).toBe(6)
      expect(byId(right).grid.w, `${right} 半幅 w=6`).toBe(6)
      expect(byId(left).grid.y, `${left}/${right} 同行`).toBe(byId(right).grid.y)
    }

    // 数组顺序 = DOM 渲染顺序 = mobile 单列堆叠的阅读顺序（先汇总卡，再分布，再时序，最后表格）
    expect(panels.map(p => p.id)).toEqual([
      'jobtype',
      'dist_host', 'dist_group',
      'ts_cpu', 'ts_mem',
      'ts_conn', 'ts_cpu_by_host',
      'ts_gpu_util', 'ts_gpu_mem',
      'jobs_table',
    ])
  })

  it('紧凑语义（task-5）：作业表排在最后，其后无面板（消除页尾固定预留空白的行为前提）', () => {
    const panels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels
    expect(panels[panels.length - 1].id).toBe('jobs_table')
  })
})
