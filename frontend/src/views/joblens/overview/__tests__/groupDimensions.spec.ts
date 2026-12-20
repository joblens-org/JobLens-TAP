import { describe, expect, it } from 'vitest'

import type { ClusterOverview, GroupDistribution } from '@/api/joblens'

import {
  effectiveGroupDimension,
  groupCell,
  groupDimensionOptions,
  isLegacyGroupOverview,
  selectableDimensionValue,
  selectedGroupDistribution,
} from '../groupDimensions'

const DASH = '—'

/** 双字段 Condor 行（Task1 §5 真实 wire 形态：physics / BES.physics.default） */
const dualFieldCondorRow = {
  scheduler: 'condor',
  condor_real_group: 'physics',
  condor_acct_group: 'BES.physics.default',
}

/** 生产 Slurm 620004 形态（account=gpupwa / group_name=physics / group_id=290） */
const slurmRow = {
  scheduler: 'slurm',
  slurm_account: 'gpupwa',
  slurm_group_name: 'physics',
  slurm_group_id: 290,
}

function distribution(id: GroupDistribution['id'], overrides: Partial<GroupDistribution> = {}): GroupDistribution {
  return {
    id,
    label: id,
    source: 'src',
    items: [{ name: 'physics', count: 2 }],
    total: 2,
    covered_count: 2,
    missing_count: 0,
    other_count: 0,
    ...overrides,
  }
}

function overviewWithDims(
  dims: GroupDistribution[],
  defaultDimension: ClusterOverview['default_group_dimension'],
): ClusterOverview {
  return {
    total: 2,
    stats: { total: 2, running: 2, idle: 0, holding: 0, completed: 0, other: 0 },
    by_job_type: [],
    by_host: [],
    by_group: [],
    scheduler_type: 'condor',
    default_group_dimension: defaultDimension,
    group_dimensions: dims,
  }
}

describe('groupCell（行级组字段单元格：只读所选维度自己的字段）', () => {
  it('brief 原样断言：Slurm unix_group 取 group_name（physics），缺失显示 —，GID 0 显示 0', () => {
    expect(
      groupCell({ scheduler: 'slurm', slurm_account: 'gpupwa', slurm_group_name: 'physics', slurm_group_id: 290 }, 'slurm_unix_group'),
    ).toBe('physics')
    expect(groupCell({ scheduler: 'slurm', slurm_account: 'gpupwa' }, 'slurm_unix_group')).toBe(DASH)
    expect(groupCell({ scheduler: 'slurm', slurm_group_id: 0 }, 'slurm_unix_gid')).toBe('0')
  })

  it('Slurm 三维各自取值：切 account 显示 gpupwa、切 GID 显示 290，不互相 fallback', () => {
    expect(groupCell(slurmRow, 'slurm_unix_group')).toBe('physics')
    expect(groupCell(slurmRow, 'slurm_account')).toBe('gpupwa')
    expect(groupCell(slurmRow, 'slurm_unix_gid')).toBe('290')
    // group_name 缺失：显示 —，而不是回退 account 或 GID（生产 Slurm620004 语义）
    expect(groupCell({ scheduler: 'slurm', slurm_account: 'gpupwa', slurm_group_id: 290 }, 'slurm_unix_group')).toBe(DASH)
  })

  it('双字段 Condor：real/acct 两维各取各字段，无值维度不借用另一维（不逐行 fallback）', () => {
    expect(groupCell(dualFieldCondorRow, 'condor_real_group')).toBe('physics')
    expect(groupCell(dualFieldCondorRow, 'condor_acct_group')).toBe('BES.physics.default')
    // INK 形态：仅 AcctGroup 有值，RealGroup 维度显示 —（不反向借用）
    expect(groupCell({ scheduler: 'condor', condor_acct_group: 'BES.physics.default' }, 'condor_real_group')).toBe(DASH)
    expect(groupCell({ scheduler: 'condor', condor_real_group: 'physics' }, 'condor_acct_group')).toBe(DASH)
  })

  it('scheduler_groups 整体缺失（旧后端行）恒 —；空白字符串同缺失；GID 非法（bool/负数）不折叠', () => {
    expect(groupCell(undefined, 'condor_real_group')).toBe(DASH)
    expect(groupCell({ scheduler: 'condor', condor_real_group: '  ' }, 'condor_real_group')).toBe(DASH)
    expect(groupCell({ scheduler: 'slurm' } as never, 'slurm_unix_gid')).toBe(DASH)
    expect(groupCell({ scheduler: 'slurm', slurm_group_id: -3 } as never, 'slurm_unix_gid')).toBe(DASH)
  })
})

describe('effectiveGroupDimension（默认与选择来自响应，不从 live 行推断）', () => {
  /** INK 形态：仅 AcctGroup 有值 → 后端默认 condor_acct_group（完整值消费） */
  const inkOverview = overviewWithDims(
    [
      distribution('condor_real_group', { label: '实验组', source: 'HepJob_RealGroup', items: [], total: 205, covered_count: 0, missing_count: 205 }),
      distribution('condor_acct_group', {
        label: '计费组',
        source: 'AcctGroup',
        items: [{ name: 'BES.physics.default', count: 150 }, { name: 'cms.prod', count: 40 }],
        total: 205,
        covered_count: 205,
        other_count: 15,
      }),
    ],
    'condor_acct_group',
  )

  /** 双字段 Condor：整快照任一行 RealGroup 非空 → 后端默认 condor_real_group */
  const dualOverview = overviewWithDims(
    [
      distribution('condor_real_group', { label: '实验组', source: 'HepJob_RealGroup' }),
      distribution('condor_acct_group', { label: '计费组', source: 'AcctGroup' }),
    ],
    'condor_real_group',
  )

  it('INK 默认 AcctGroup：未选时生效维度为后端 default（不从行推断），分布取完整 items', () => {
    expect(effectiveGroupDimension(inkOverview, null)).toBe('condor_acct_group')
    const dist = selectedGroupDistribution(inkOverview, 'condor_acct_group')
    expect(dist?.items).toEqual([{ name: 'BES.physics.default', count: 150 }, { name: 'cms.prod', count: 40 }])
    expect(dist?.missing_count).toBe(0)
    // RealGroup 维度诚实表达全缺，不借用 AcctGroup
    expect(selectedGroupDistribution(inkOverview, 'condor_real_group')?.items).toEqual([])
    expect(selectedGroupDistribution(inkOverview, 'condor_real_group')?.missing_count).toBe(205)
  })

  it('双字段 Condor：默认 RealGroup；用户切到 acct_group 生效且不逐行补', () => {
    expect(effectiveGroupDimension(dualOverview, null)).toBe('condor_real_group')
    expect(effectiveGroupDimension(dualOverview, 'condor_acct_group')).toBe('condor_acct_group')
    expect(effectiveGroupDimension(dualOverview, 'condor_real_group')).toBe('condor_real_group')
  })

  it('用户选择不在响应维度集合（跨簇残留）→ 回退后端 default，不猜', () => {
    expect(effectiveGroupDimension(dualOverview, 'slurm_unix_group')).toBe('condor_real_group')
    expect(effectiveGroupDimension(inkOverview, 'slurm_unix_gid')).toBe('condor_acct_group')
  })

  it('旧响应（无新维度元数据）与未加载 → null（legacy 由表格/分布卡片另行标注）', () => {
    const legacy: ClusterOverview = { total: 1, stats: { total: 1, running: 1, idle: 0, holding: 0, completed: 0, other: 0 }, by_job_type: [], by_host: [], by_group: [] }
    expect(effectiveGroupDimension(legacy, 'condor_real_group')).toBeNull()
    expect(effectiveGroupDimension(null, 'condor_real_group')).toBeNull()
    expect(effectiveGroupDimension(overviewWithDims([], 'condor_real_group'), null)).toBeNull()
  })
})

describe('isLegacyGroupOverview（旧响应明确标注，不伪称新维度）', () => {
  it('已加载但缺 group_dimensions 新键 → legacy；新响应/未加载 → 非 legacy', () => {
    const legacy: ClusterOverview = { total: 1, stats: { total: 1, running: 1, idle: 0, holding: 0, completed: 0, other: 0 }, by_job_type: [], by_host: [], by_group: [] }
    expect(isLegacyGroupOverview(legacy)).toBe(true)
    expect(isLegacyGroupOverview(overviewWithDims([distribution('condor_real_group')], 'condor_real_group'))).toBe(false)
    expect(isLegacyGroupOverview(null)).toBe(false)
  })
})

describe('groupDimensionOptions（选择器选项标明源字段）', () => {
  it('label 形如 label（source）；旧响应/未加载 → 空数组（选择器不出现）', () => {
    const dims = [distribution('condor_real_group', { label: '实验组', source: 'HepJob_RealGroup' }), distribution('condor_acct_group', { label: '计费组', source: 'AcctGroup' })]
    expect(groupDimensionOptions(overviewWithDims(dims, 'condor_real_group'))).toEqual([
      { value: 'condor_real_group', label: '实验组（HepJob_RealGroup）' },
      { value: 'condor_acct_group', label: '计费组（AcctGroup）' },
    ])
    expect(groupDimensionOptions(null)).toEqual([])
  })
})

describe('fix1 F2/F3：异常 default 的显式回退与事件值校验（review Important/Minor 闭环）', () => {
  const dualDims = [
    distribution('condor_real_group', { label: '实验组', source: 'HepJob_RealGroup' }),
    distribution('condor_acct_group', { label: '计费组', source: 'AcctGroup' }),
  ]

  it('F2：dims 合法但 default 缺失 → 生效维度显式取集合首个合法维度（标题/选择器/图表/表格一致，不静默走 legacy by_group）', () => {
    const overview = overviewWithDims(dualDims, undefined)
    expect(effectiveGroupDimension(overview, null)).toBe('condor_real_group')
    // 数据面按该生效维度一致消费（不做跨字段 fallback）
    expect(selectedGroupDistribution(overview, effectiveGroupDimension(overview, null))?.id).toBe('condor_real_group')
  })

  it('F2：default 为非法 id（不在维度集合）→ 回退集合首个合法维度', () => {
    const overview = overviewWithDims(dualDims, 'slurm_unix_group' as never)
    expect(effectiveGroupDimension(overview, null)).toBe('condor_real_group')
    // 用户残留选择同样不在集合：仍回退首个合法维度
    expect(effectiveGroupDimension(overview, 'slurm_unix_gid' as never)).toBe('condor_real_group')
  })

  it('F2：dims 存在但全部 id 非法 → 无可用维度（null），由展示层显式标不可用，不用旧数据冒充', () => {
    const bogus = { id: 'bogus' as never, label: 'x', source: 's', items: [], total: 0, covered_count: 0, missing_count: 0, other_count: 0 }
    const overview = overviewWithDims([bogus], 'bogus' as never)
    expect(effectiveGroupDimension(overview, null)).toBeNull()
    expect(effectiveGroupDimension(overview, 'bogus' as never)).toBeNull()
  })

  it('F2：dims 混含非法 id → 过滤非法维度后仍可用（首个合法维度生效）', () => {
    const mixed = [distribution('condor_real_group'), { id: 'bogus' as never, label: 'x', source: 's', items: [], total: 0, covered_count: 0, missing_count: 0, other_count: 0 }]
    expect(effectiveGroupDimension(overviewWithDims(mixed, 'bogus' as never), null)).toBe('condor_real_group')
  })

  it('F3：selectableDimensionValue 只放行 options 内的合法 id，非法值拒绝（事件侧真实校验行为）', () => {
    const options = groupDimensionOptions(overviewWithDims(dualDims, 'condor_real_group'))
    expect(selectableDimensionValue('condor_acct_group', options)).toBe('condor_acct_group')
    expect(selectableDimensionValue('condor_real_group', options)).toBe('condor_real_group')
    expect(selectableDimensionValue('slurm_unix_group', options)).toBeNull()
    expect(selectableDimensionValue('bogus', options)).toBeNull()
    expect(selectableDimensionValue(undefined, options)).toBeNull()
    expect(selectableDimensionValue(null, options)).toBeNull()
  })

  it('groupDimensionOptions 过滤非法 id 维度（异常响应不产生死选项）', () => {
    const mixed = [distribution('condor_real_group'), { id: 'bogus' as never, label: 'x', source: 's', items: [], total: 0, covered_count: 0, missing_count: 0, other_count: 0 }]
    expect(groupDimensionOptions(overviewWithDims(mixed, 'condor_real_group'))).toEqual([
      { value: 'condor_real_group', label: 'condor_real_group（src）' },
    ])
  })
})
