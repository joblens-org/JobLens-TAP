import { describe, expect, it } from 'vitest'

import type { ClusterOverview, JobLiveRow, PanelConfig } from '@/api/joblens'
import { DEFAULT_OVERVIEW_DASHBOARD } from '../../composables/defaultOverviewDashboard'
import {
  OVERVIEW_PANEL_TYPES,
  isOverviewPanelEmpty,
  isOverviewPanelPending,
  resolveOverviewPanelProps,
  type OverviewDataContext,
} from '../panelDispatch'

/** 面板构造：line 面板 id 对齐 TS_PANEL_KEYS，其余 id = type */
function makePanel(type: PanelConfig['type'], overrides: Partial<PanelConfig> = {}): PanelConfig {
  return {
    type,
    id: type === 'line' ? 'ts_cpu' : type,
    title: type,
    grid: { x: 0, y: 0, w: 6, h: 4 },
    metric: { collector: 'overview', output: 'by_host' },
    ...overrides,
  }
}

function liveRow(overrides: Partial<JobLiveRow> = {}): JobLiveRow {
  return {
    job_id: '21601.0',
    cluster_tag: 'tagA',
    owner: 'wzycc',
    job_type: 'jupyter',
    group: 'juno',
    host: 'node01',
    job_start_time: '2026-11-03T09:00:00+08:00',
    cpu_percent: 12.5,
    mem_mb: 2048,
    connections: 7,
    pid: '4320',
    cpu_sample_time: '2026-11-03T09:00:10+08:00',
    net_sample_time: '2026-11-03T09:00:11+08:00',
    ...overrides,
  }
}

const overviewFixture: ClusterOverview = {
  total: 2,
  stats: { total: 2, running: 2, idle: 0, holding: 0, completed: 0, other: 0 },
  by_job_type: [{ name: 'jupyter', count: 2 }],
  by_host: [{ name: 'node01', count: 1 }],
  by_group: [],
}

const baseContext: OverviewDataContext = {
  overview: overviewFixture,
  live: [liveRow()],
  liveLoaded: true,
  ts: { ts_cpu: { timestamp: ['t0', 't1'], value: [1, null] } },
}

describe('OVERVIEW_PANEL_TYPES 与默认布局对齐', () => {
  it('默认布局的每个面板 type 都在总览注册表覆盖范围内', () => {
    const dashboardTypes = DEFAULT_OVERVIEW_DASHBOARD.tabs[0].panels.map(p => p.type)
    for (const type of dashboardTypes) {
      expect(OVERVIEW_PANEL_TYPES, `面板 type ${type} 应被总览注册表覆盖`).toContain(type)
    }
  })
})

describe('resolveOverviewPanelProps 按 type 分发数据域', () => {
  it('line：按 panel.id 从 ts 取 {timestamp, value} 形状数据作 sectionData，连同 panel 一起传', () => {
    const panel = makePanel('line')
    const props = resolveOverviewPanelProps(panel, baseContext)
    expect(props).toEqual({ panel, sectionData: baseContext.ts.ts_cpu })
    // 引用一致：ts 面板数据原样透传，不做键选取/补零
    expect(props?.sectionData).toBe(baseContext.ts.ts_cpu)
  })

  it('stat/text 同属 ts 域：同样按 panel.id 取 PanelData', () => {
    const statPanel = makePanel('stat', { id: 'ts_mem' })
    expect(resolveOverviewPanelProps(statPanel, baseContext)?.sectionData).toBeUndefined()
    // ts.ts_mem 不存在 → undefined（LinePanel/StatPanel 自身兜底空态）
    expect(resolveOverviewPanelProps(statPanel, { ...baseContext, ts: { ts_mem: baseContext.ts.ts_cpu } })?.sectionData)
      .toBe(baseContext.ts.ts_cpu)
  })

  it('distribution：按 metric.output 取 cluster_overview 分布（by_host）', () => {
    const props = resolveOverviewPanelProps(makePanel('distribution'), baseContext)
    expect(props?.data).toBe(overviewFixture.by_host)
  })

  it('jobtype：按 metric.output 取 by_job_type', () => {
    const props = resolveOverviewPanelProps(
      makePanel('jobtype', { metric: { collector: 'overview', output: 'by_job_type' } }),
      baseContext,
    )
    expect(props?.data).toBe(overviewFixture.by_job_type)
  })

  it('distribution 带未知 output：data 为 undefined，不猜测数据来源', () => {
    const props = resolveOverviewPanelProps(
      makePanel('distribution', { metric: { collector: 'overview', output: 'nope' } }),
      baseContext,
    )
    expect(props).toEqual({ data: undefined })
  })

  it('jobs：整份 running_jobs_live 行数组（rows 与 live 引用一致）', () => {
    const props = resolveOverviewPanelProps(
      makePanel('jobs', { metric: { collector: 'live', output: 'jobs' } }),
      baseContext,
    )
    expect(props?.rows).toBe(baseContext.live)
  })

  it('detail 专用 type（table）不在总览注册表范围：返回 undefined', () => {
    expect(resolveOverviewPanelProps(makePanel('table'), baseContext)).toBeUndefined()
  })

  it('overview 尚未加载（null）时分布面板 data 为 undefined 而非抛错', () => {
    const props = resolveOverviewPanelProps(makePanel('distribution'), { ...baseContext, overview: null })
    expect(props).toEqual({ data: undefined })
  })
})

describe('isOverviewPanelPending（loading 且数据域未到位 → 骨架）', () => {
  it('loading 为 false 时恒不 pending', () => {
    const emptyContext: OverviewDataContext = { overview: null, live: [], liveLoaded: false, ts: {} }
    for (const type of ['line', 'distribution', 'jobtype', 'jobs'] as const) {
      expect(isOverviewPanelPending(makePanel(type), emptyContext, false)).toBe(false)
    }
  })

  it('line：ts[panel.id] 缺失 → pending；到位 → 不 pending', () => {
    const missing = makePanel('line', { id: 'ts_gpu_util' })
    expect(isOverviewPanelPending(missing, baseContext, true)).toBe(true)
    expect(isOverviewPanelPending(makePanel('line'), baseContext, true)).toBe(false)
  })

  it('distribution/jobtype：overview 未加载（null）→ pending；已加载 → 不 pending', () => {
    const nullOverview: OverviewDataContext = { ...baseContext, overview: null }
    expect(isOverviewPanelPending(makePanel('distribution'), nullOverview, true)).toBe(true)
    expect(isOverviewPanelPending(makePanel('jobtype'), nullOverview, true)).toBe(true)
    expect(isOverviewPanelPending(makePanel('distribution'), baseContext, true)).toBe(false)
  })

  it('jobs：live 已加载（liveLoaded=true）时空数组 = 真无作业 → 不 pending', () => {
    const loadedEmpty: OverviewDataContext = { ...baseContext, live: [], liveLoaded: true }
    expect(isOverviewPanelPending(makePanel('jobs'), loadedEmpty, true)).toBe(false)
  })

  it('jobs：首拉未完成（liveLoaded=false）时 live=[] 无法区分真无作业 → pending 骨架', () => {
    // 首屏/首拉失败后：loading=true 且从未成功拉过 live，空数组是"未加载"而非"无作业"
    const unloaded: OverviewDataContext = { overview: null, live: [], liveLoaded: false, ts: {} }
    expect(isOverviewPanelPending(makePanel('jobs'), unloaded, true)).toBe(true)
  })
})

describe('isOverviewPanelEmpty（非 loading 的真实无样本 → 语义空态，不渲染假空图）', () => {
  it('ts 面板：数据缺失/空时间轴/全 null 序列 → 空；有样本 → 非空', () => {
    const line = makePanel('line')
    expect(isOverviewPanelEmpty(line, { ...baseContext, ts: {} })).toBe(true)
    expect(isOverviewPanelEmpty(line, { ...baseContext, ts: { ts_cpu: { timestamp: [], value: [] } } })).toBe(true)
    expect(isOverviewPanelEmpty(line, { ...baseContext, ts: { ts_cpu: { timestamp: ['t0'], value: [null] } } })).toBe(true)
    expect(isOverviewPanelEmpty(line, baseContext)).toBe(false)
  })

  it('ts host 模式：空记录/全 null 序列 → 空；任一主机有样本 → 非空', () => {
    const hostPanel = makePanel('line', { id: 'ts_cpu_by_host' })
    expect(isOverviewPanelEmpty(hostPanel, { ...baseContext, ts: { ts_cpu_by_host: { timestamp: ['t0'], value: {} } } })).toBe(true)
    expect(isOverviewPanelEmpty(hostPanel, { ...baseContext, ts: { ts_cpu_by_host: { timestamp: ['t0'], value: { n1: [null] } } } })).toBe(true)
    expect(isOverviewPanelEmpty(hostPanel, { ...baseContext, ts: { ts_cpu_by_host: { timestamp: ['t0'], value: { n1: [null], n2: [3] } } } })).toBe(false)
  })

  it('GPU 合法空数据（响应无该指标序列）→ 空，不渲染 0..1 假空坐标', () => {
    const gpu = makePanel('line', { id: 'ts_gpu_util' })
    expect(isOverviewPanelEmpty(gpu, { ...baseContext, ts: { ts_gpu_util: { timestamp: ['t0', 't1'], value: [] } } })).toBe(true)
  })

  it('distribution/jobtype：数据缺失或空数组 → 空；有分布数据 → 非空', () => {
    expect(isOverviewPanelEmpty(makePanel('distribution'), baseContext)).toBe(false)
    const jobtype = makePanel('jobtype', { metric: { collector: 'overview', output: 'by_job_type' } })
    expect(isOverviewPanelEmpty(jobtype, baseContext)).toBe(false)
    const emptyDistribution = { ...baseContext, overview: { ...overviewFixture, by_host: [] } }
    expect(isOverviewPanelEmpty(makePanel('distribution'), emptyDistribution)).toBe(true)
    expect(isOverviewPanelEmpty(makePanel('distribution'), { ...baseContext, overview: null })).toBe(true)
  })

  it('jobs：空数组是表格自身空态（暂无运行中作业文案），不走面板级空态', () => {
    expect(isOverviewPanelEmpty(makePanel('jobs'), { ...baseContext, live: [] })).toBe(false)
  })
})
