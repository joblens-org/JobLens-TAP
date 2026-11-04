import { describe, expect, it } from 'vitest'

import type { PanelConfig } from '@/api/joblens'

import { DEFAULT_OVERVIEW_DASHBOARD } from '../defaultOverviewDashboard'
import { planTimeseriesRequests } from '../queryPlanner'

const panels = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels

function comboKey(request: { collector: string; groupBy: string }): string {
  return `${request.collector}|${request.groupBy}`
}

describe('planTimeseriesRequests（从默认面板定义推导，删除手工第二份 TS 面板列表）', () => {
  it('默认面板恰好规划 4 个去重请求组合：六 ts 面板共享四请求', () => {
    const plan = planTimeseriesRequests(panels)
    expect(plan.requests.map(comboKey).sort()).toEqual(['cpumem|host', 'cpumem|none', 'gpu|none', 'net|none'].sort())
  })

  it('bindings 覆盖全部六个 ts 面板，键为 panel.id、metric 为 panel.metric.output', () => {
    const plan = planTimeseriesRequests(panels)
    expect(plan.bindings.map(b => b.key).sort()).toEqual(
      ['ts_conn', 'ts_cpu', 'ts_cpu_by_host', 'ts_gpu_mem', 'ts_gpu_util', 'ts_mem'].sort(),
    )
    const byKey = new Map(plan.bindings.map(b => [b.key, b]))
    expect(comboKey(byKey.get('ts_cpu')!.request)).toBe('cpumem|none')
    expect(byKey.get('ts_cpu')!.metric).toBe('cpu_percent')
    expect(comboKey(byKey.get('ts_mem')!.request)).toBe('cpumem|none')
    expect(byKey.get('ts_mem')!.metric).toBe('mem_mb')
    expect(comboKey(byKey.get('ts_conn')!.request)).toBe('net|none')
    expect(comboKey(byKey.get('ts_cpu_by_host')!.request)).toBe('cpumem|host')
    expect(comboKey(byKey.get('ts_gpu_util')!.request)).toBe('gpu|none')
    expect(byKey.get('ts_gpu_util')!.metric).toBe('gpu_util')
    expect(comboKey(byKey.get('ts_gpu_mem')!.request)).toBe('gpu|none')
    expect(byKey.get('ts_gpu_mem')!.metric).toBe('mem_mb')
  })

  it('合成新增同源指标面板：请求仍 4 个（共享 cpumem|none），新 binding 存在且不改既有绑定', () => {
    const cpuPanel = panels.find(p => p.id === 'ts_cpu')!
    const clonedPanels: PanelConfig[] = [
      ...panels,
      { ...cpuPanel, id: 'extra-cpu', metric: { collector: 'cpumem', output: 'new_metric' } },
    ]
    const plan = planTimeseriesRequests(clonedPanels)
    expect(plan.requests).toHaveLength(4)
    const extra = plan.bindings.find(b => b.key === 'extra-cpu')
    expect(extra, '新 binding 存在').toBeDefined()
    expect(comboKey(extra!.request)).toBe('cpumem|none')
    expect(extra!.metric).toBe('new_metric')
    // 既有绑定不变
    expect(plan.bindings.find(b => b.key === 'ts_cpu')?.metric).toBe('cpu_percent')
  })

  it('改变 grid/title 不影响请求与绑定', () => {
    const base = planTimeseriesRequests(panels)
    const retitled = panels.map(p => ({ ...p, title: `${p.title}!`, grid: { ...p.grid, w: 12, y: 99 } }))
    const plan = planTimeseriesRequests(retitled)
    expect(plan.requests.map(comboKey).sort()).toEqual(base.requests.map(comboKey).sort())
    expect(plan.bindings).toEqual(base.bindings)
  })

  it('非时序面板（distribution/jobtype/jobs）不产生请求与绑定', () => {
    const overviewPanels = panels.filter(p => ['distribution', 'jobtype', 'jobs'].includes(p.type))
    const plan = planTimeseriesRequests(overviewPanels)
    expect(plan.requests).toEqual([])
    expect(plan.bindings).toEqual([])
  })

  it('line 面板带非法 collector/groupBy（overview 域/未知聚合）被跳过，不猜测请求', () => {
    const bogus: PanelConfig[] = [
      {
        id: 'bad_panel',
        type: 'line',
        title: '坏面板',
        grid: { x: 0, y: 0, w: 6, h: 4 },
        metric: { collector: 'overview', output: 'by_host' },
        options: { groupBy: 'none' },
      },
      {
        id: 'bad_panel2',
        type: 'line',
        title: '坏面板2',
        grid: { x: 0, y: 0, w: 6, h: 4 },
        metric: { collector: 'cpumem', output: 'cpu_percent' },
        options: { groupBy: 'cluster' },
      },
    ]
    expect(planTimeseriesRequests(bogus)).toEqual({ requests: [], bindings: [] })
  })
})
