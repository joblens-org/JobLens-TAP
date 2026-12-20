import { describe, expect, it } from 'vitest'

import type { ClusterOverview, JobLiveRow, PanelConfig } from '@/api/joblens'
import { DEFAULT_OVERVIEW_DASHBOARD } from '../../composables/defaultOverviewDashboard'
import {
  OVERVIEW_PANEL_TYPES,
  isOverviewPanelEmpty,
  isOverviewPanelPending,
  overviewPanelEmptyText,
  overviewPanelTitle,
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
  groupDimension: null,
  hasCluster: true,
  clusterName: 'c1',
}

/** Task2 组维度 overview fixture（Condor 双维，Task1 wire 同源） */
const groupDims: NonNullable<ClusterOverview['group_dimensions']> = [
  { id: 'condor_real_group', label: '实验组', source: 'HepJob_RealGroup', items: [{ name: 'physics', count: 1 }], total: 2, covered_count: 1, missing_count: 1, other_count: 0 },
  { id: 'condor_acct_group', label: '计费组', source: 'AcctGroup', items: [{ name: 'BES.physics.default', count: 1 }, { name: 'cms.prod', count: 1 }], total: 2, covered_count: 2, missing_count: 0, other_count: 0 },
]
const groupOverview: ClusterOverview = {
  ...overviewFixture,
  scheduler_type: 'condor',
  default_group_dimension: 'condor_real_group',
  group_dimensions: groupDims,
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
    const emptyContext: OverviewDataContext = { overview: null, live: [], liveLoaded: false, ts: {}, groupDimension: null, hasCluster: false, clusterName: '' }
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
    const unloaded: OverviewDataContext = { overview: null, live: [], liveLoaded: false, ts: {}, groupDimension: null, hasCluster: true, clusterName: 'c1' }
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

describe('组维度消费（Task2：图表与表格共用同一所选维度）', () => {
  const groupPanel = (overrides: Partial<PanelConfig> = {}): PanelConfig =>
    makePanel('distribution', { id: 'dist_group', metric: { collector: 'overview', output: 'by_group' }, ...overrides })

  it('distribution by_group 新模式：传所选维度的 distribution 对象（items 数据面）', () => {
    const ctx: OverviewDataContext = { ...baseContext, overview: groupOverview, groupDimension: 'condor_acct_group' }
    const props = resolveOverviewPanelProps(groupPanel(), ctx)
    expect(props?.distribution).toBe(groupDims[1])
    expect(props?.data).toBeUndefined() // 不再读旧 by_group
  })

  it('distribution by_group 旧响应（legacy）：传 data=by_group，不伪造 distribution', () => {
    const props = resolveOverviewPanelProps(groupPanel(), { ...baseContext, groupDimension: null })
    expect(props?.data).toBe(overviewFixture.by_group)
    expect(props?.distribution).toBeUndefined()
  })

  it('by_job_type / by_host 面板不受组维度影响', () => {
    const ctx: OverviewDataContext = { ...baseContext, overview: groupOverview, groupDimension: 'condor_acct_group' }
    expect(resolveOverviewPanelProps(makePanel('jobtype', { metric: { collector: 'overview', output: 'by_job_type' } }), ctx)?.data)
      .toBe(groupOverview.by_job_type)
    expect(resolveOverviewPanelProps(makePanel('distribution'), ctx)?.data).toBe(groupOverview.by_host)
  })

  it('jobs：传 rows + groupDimension + groupLabel（所选维度语义与值一致）', () => {
    const ctx: OverviewDataContext = { ...baseContext, overview: groupOverview, groupDimension: 'condor_acct_group' }
    const props = resolveOverviewPanelProps(makePanel('jobs'), ctx)
    expect(props?.rows).toBe(baseContext.live)
    expect(props?.groupDimension).toBe('condor_acct_group')
    expect(props?.groupLabel).toBe('计费组')
  })

  it('jobs legacy（已加载但无新键）：groupLabel 明确标「组（旧版兼容）」、groupDimension null', () => {
    const props = resolveOverviewPanelProps(makePanel('jobs'), baseContext)
    expect(props?.groupLabel).toBe('组（旧版兼容）')
    expect(props?.groupDimension).toBeNull()
  })

  it('jobs overview 未加载：groupLabel null（中性 Group 表头，不伪称 legacy）', () => {
    const props = resolveOverviewPanelProps(makePanel('jobs'), { ...baseContext, overview: null, groupDimension: null })
    expect(props?.groupLabel).toBeNull()
  })

  it('overviewPanelTitle：新模式标题带所选维度 label（source）；legacy 标旧版兼容；其余面板原标题', () => {
    const ctx: OverviewDataContext = { ...baseContext, overview: groupOverview, groupDimension: 'condor_acct_group' }
    expect(overviewPanelTitle(groupPanel(), ctx)).toBe('distribution · 计费组（AcctGroup）')
    expect(overviewPanelTitle(groupPanel(), baseContext)).toBe('distribution（旧版兼容）')
    expect(overviewPanelTitle(makePanel('line'), ctx)).toBe('line')
    // 维度未生效（未加载）且非 legacy：原标题原样
    const loadingCtx: OverviewDataContext = { ...baseContext, overview: null, groupDimension: null }
    expect(overviewPanelTitle(groupPanel(), loadingCtx)).toBe('distribution')
  })

  it('overviewPanelEmptyText：无 RUNNING 与有 RUNNING 全缺所选字段使用不同文案', () => {
    const noRunning: OverviewDataContext = {
      ...baseContext,
      overview: { ...groupOverview, group_dimensions: [{ ...groupDims[0], total: 0, covered_count: 0, items: [] }, groupDims[1]] },
      groupDimension: 'condor_real_group',
    }
    expect(overviewPanelEmptyText(groupPanel(), noRunning)).toBe('暂无运行中作业')

    const allMissing: OverviewDataContext = {
      ...baseContext,
      overview: { ...groupOverview, group_dimensions: [{ ...groupDims[0], total: 2, covered_count: 0, missing_count: 2, items: [] }, groupDims[1]] },
      groupDimension: 'condor_real_group',
    }
    expect(overviewPanelEmptyText(groupPanel(), allMissing)).toBe('运行中作业均未携带该维度字段')

    // legacy 与有数据面板：默认文案
    expect(overviewPanelEmptyText(groupPanel(), baseContext)).toBe('暂无数据')
    expect(overviewPanelEmptyText(makePanel('line'), baseContext)).toBe('暂无数据')
  })
})

describe('fix1 P1/F2：items 空仍可见计数说明、异常元数据显式不可用（parent 复现闭环）', () => {
  const groupPanel = (overrides: Partial<PanelConfig> = {}): PanelConfig =>
    makePanel('distribution', { id: 'dist_group', metric: { collector: 'overview', output: 'by_group' }, ...overrides })

  it('P1：新维度面板（元数据存在）不再走卡片级空分支——items 空由面板自带语义空态渲染（说明行不丢）', () => {
    const noItems: OverviewDataContext = {
      ...baseContext,
      overview: { ...groupOverview, group_dimensions: [{ ...groupDims[0], items: [], total: 2, covered_count: 0, missing_count: 2 }, groupDims[1]] },
      groupDimension: 'condor_real_group',
    }
    // 修订原契约：items 空不再是卡片级 empty（旧实现会整段丢失来源/other/missing 说明）
    expect(isOverviewPanelEmpty(groupPanel(), noItems)).toBe(false)
    // props 携带空态文案，面板据此渲染语义空态 + 计数说明
    const props = resolveOverviewPanelProps(groupPanel(), noItems)
    expect(props?.distribution).toEqual(noItems.overview?.group_dimensions?.[0])
    expect(props?.emptyText).toBe('运行中作业均未携带该维度字段')
  })

  it('P1：空队列（total 0）同样携带说明数据面与「暂无运行中作业」文案（0 计数可见）', () => {
    const noRunning: OverviewDataContext = {
      ...baseContext,
      overview: { ...groupOverview, group_dimensions: [{ ...groupDims[0], items: [], total: 0, covered_count: 0, missing_count: 0 }, groupDims[1]] },
      groupDimension: 'condor_real_group',
    }
    expect(isOverviewPanelEmpty(groupPanel(), noRunning)).toBe(false)
    const props = resolveOverviewPanelProps(groupPanel(), noRunning)
    expect(props?.emptyText).toBe('暂无运行中作业')
  })

  it('F2：dims 存在但无可用维度 → distribution null + 「组维度元数据不可用」，不回落 legacy by_group 冒充', () => {
    const badDims: OverviewDataContext = {
      ...baseContext,
      overview: {
        ...groupOverview,
        group_dimensions: [{ id: 'bogus' as never, label: 'x', source: 's', items: [], total: 0, covered_count: 0, missing_count: 0, other_count: 0 }],
      },
      groupDimension: null,
    }
    const props = resolveOverviewPanelProps(groupPanel(), badDims)
    expect(props?.distribution).toBeNull()
    expect(props?.data).toBeUndefined() // 不用旧 by_group 冒充
    expect(props?.emptyText).toBe('组维度元数据不可用')
    expect(isOverviewPanelEmpty(groupPanel(), badDims)).toBe(false) // 面板自带空态，非卡片级
  })

  it('legacy（无元数据）保持既有行为：data=by_group、卡片级空态文案「暂无数据」', () => {
    const props = resolveOverviewPanelProps(groupPanel(), baseContext)
    expect(props?.data).toBe(overviewFixture.by_group)
    expect(props?.emptyText).toBeUndefined() // legacy 不携带面板空态文案
    expect(isOverviewPanelEmpty(groupPanel(), { ...baseContext, overview: { ...overviewFixture, by_group: [] } })).toBe(true)
    expect(overviewPanelEmptyText(groupPanel(), { ...baseContext, overview: { ...overviewFixture, by_group: [] } })).toBe('暂无数据')
  })
})

describe('final-fix I-1：异常元数据（无可用维度）表格诚实态——不静默回退旧 group', () => {
  /** 元数据存在但全部 id 非法（违约响应形态）：effectiveGroupDimension → null */
  const badDimsOverview: ClusterOverview = {
    ...groupOverview,
    group_dimensions: [
      { id: 'unsupported_dimension' as never, label: 'Unix组', source: 'group_name', items: [{ name: 'physics', count: 1 }], total: 2, covered_count: 1, missing_count: 1, other_count: 0 },
      { id: 'unsupported_account' as never, label: '计费账户', source: 'account', items: [{ name: 'gpupwa', count: 2 }], total: 2, covered_count: 2, missing_count: 0, other_count: 0 },
    ],
  }
  const badDimsContext: OverviewDataContext = { ...baseContext, overview: badDimsOverview, groupDimension: null }

  it('jobs：该态 groupLabel 显式「组维度元数据不可用」+ groupUnavailable=true（行值渲染 —，不混合新旧语义）', () => {
    const props = resolveOverviewPanelProps(makePanel('jobs'), badDimsContext)
    expect(props?.groupDimension).toBeNull()
    expect(props?.groupLabel).toBe('组维度元数据不可用')
    expect(props?.groupUnavailable).toBe(true)
  })

  it('jobs：legacy / 未加载 / 正常维度 → groupUnavailable=false（既有行为零改动）', () => {
    // legacy（已加载、无新键）：旧 group 值照常，标注旧版兼容
    const legacyProps = resolveOverviewPanelProps(makePanel('jobs'), baseContext)
    expect(legacyProps?.groupUnavailable).toBe(false)
    expect(legacyProps?.groupLabel).toBe('组（旧版兼容）')
    // 未加载：中性 Group 表头
    const unloadedProps = resolveOverviewPanelProps(makePanel('jobs'), { ...baseContext, overview: null, groupDimension: null })
    expect(unloadedProps?.groupUnavailable).toBe(false)
    expect(unloadedProps?.groupLabel).toBeNull()
    // 正常维度：维度 label
    const validProps = resolveOverviewPanelProps(
      makePanel('jobs'),
      { ...baseContext, overview: groupOverview, groupDimension: 'condor_acct_group' },
    )
    expect(validProps?.groupUnavailable).toBe(false)
    expect(validProps?.groupLabel).toBe('计费组')
  })
})
