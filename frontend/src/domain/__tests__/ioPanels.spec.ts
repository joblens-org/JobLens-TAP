import { describe, expect, it } from 'vitest'
import type { PanelConfig } from '@/api/types'
import { ioPanelPresets, ioSeriesKeys, metricUnitSuffix, normalizeIoPanel, panelLibraryItems, resolveIoView } from '../ioPanels'
import { normalizeDashboardConfig } from '@/views/joblens/detail/components/dashboardMigrate'

function panel(overrides: Partial<PanelConfig> = {}): PanelConfig {
  return {
    id: 'io', title: 'I/O Speed(kernel-based)', type: 'line',
    grid: { x: 2, y: 7, w: 5, h: 6 },
    metric: { collector: 'io', output: 'job_io' }, ...overrides,
  }
}

describe('IO 面板量纲隔离', () => {
  it('组件库从新 IO 输出展开独立视图并使用热力图展示时延', () => {
    const items = panelLibraryItems('new_io_usage', [
      { key: 'job_io', name: '文件 IO', unit: 'bytes_per_sec', chart: 'line' },
      { key: 'job_io_latency', name: 'IO 时延分布', unit: 'count', chart: 'line' },
    ])
    expect(items.map(item => item.type)).toEqual(['fileio', 'line', 'table', 'line', 'ioheat'])
    expect(new Set(items.map(item => item.key)).size).toBe(5)
  })

  it('即使旧配置白名单混入累计量也不会污染速率轴', () => {
    const before = panel({ options: { series: ['read_speed', 'write_speed', 'read_bytes_total', 'read_iops'] } })
    expect(ioSeriesKeys(['read_speed', 'write_speed', 'read_bytes_total', 'read_iops'], before))
      .toEqual(['read_speed', 'write_speed'])
  })

  it('总量表只保留字节累计列并与速率及次数单位分离', () => {
    expect(ioSeriesKeys(['read_speed', 'read_bytes_total', 'write_bytes_total', 'read_iops'], panel({ type: 'table' })))
      .toEqual(['read_bytes_total', 'write_bytes_total'])
    expect(metricUnitSuffix('bytes', 2)).toBe('MiB')
    expect(metricUnitSuffix('bytes_per_sec', 2)).toBe('MiB/s')
    expect(metricUnitSuffix('ops_per_sec', 2)).toBe('ops/s')
    // task-5：显式 MiB 单位（overview ts_mem/ts_gpu_mem 原始数值已是 MiB）
    // 后缀恒为 MiB，不做 1024 幂缩放（power 参数对显式单位无效）
    expect(metricUnitSuffix('MiB')).toBe('MiB')
    expect(metricUnitSuffix('MiB', 3)).toBe('MiB')
  })
  it('同一数据输出提供文件、速率、总量和 IOPS 四种独立视图', () => {
    expect(ioPanelPresets.map(p => [p.view, p.type, p.unit])).toEqual([
      ['files', 'fileio', 'bytes'], ['speed', 'line', 'bytes_per_sec'],
      ['totals', 'table', 'bytes'], ['iops', 'line', 'ops_per_sec'],
    ])
  })

  it('旧 Speed 面板默认只使用速率字段', () => {
    expect(resolveIoView(panel())).toMatchObject({
      unit: 'bytes_per_sec', series: ['read_speed', 'write_speed'],
    })
  })

  it('误建的新文件面板迁移成文件树并保留位置和标题', () => {
    const before = panel({ title: '文件 IO', metric: { collector: 'new_io_usage', output: 'job_io' } })
    expect(normalizeIoPanel(before)).toMatchObject({ type: 'fileio', grid: before.grid, title: before.title })
    expect(before.type).toBe('line')
  })

  it('误建的时延折线迁移为热力图', () => {
    expect(normalizeIoPanel(panel({ metric: { collector: 'new_io_usage', output: 'job_io_latency' } })).type).toBe('ioheat')
  })

  it('旧自定义 IOPS 白名单归一到次数每秒而不是字节', () => {
    expect(resolveIoView(panel({ options: { series: ['read_iops', 'write_iops'], unit: 'bytes_per_sec' } })))
      .toMatchObject({ view: 'iops', unit: 'ops_per_sec' })
  })
})

describe('已保存看板迁移', () => {
  it.each([1, 2])('v%s 旧 IO 配置迁移采集器并保留用户属性', version => {
    // 前提：已保存的旧采集器面板，含自定义展示选项。
    const before = panel({ options: { legend: false, series: ['read_speed'] } })
    const raw = version === 1 ? { version, panels: [before] }
      : { version, ioPanelVersion: 1, tabs: [{ id: 'a', label: 'A', panels: [before] }] }
    // 操作：读取持久化配置。
    const migrated = normalizeDashboardConfig(raw).tabs.flatMap(t => t.panels)[0]
    // 结果：新采集器替代旧查询，布局和用户选项保留。
    expect(migrated).toMatchObject({ id: before.id, title: before.title, grid: before.grid,
      metric: { collector: 'new_io_usage', output: 'job_io' }, options: before.options })
    expect(before.metric.collector).toBe('io')
  })
  it('不修改非 IO 面板且兼容 v1 看板', () => {
    const cpu = panel({ metric: { collector: 'cpumem', output: 'job_cpu' } })
    const migrated = normalizeDashboardConfig({ version: 1, panels: [cpu] })
    expect(migrated.tabs.flatMap(t => t.panels)).toEqual([cpu])
  })

  it('已有累计量和 IOPS 不重复追加', () => {
    const panels = [panel(), panel({ id: 'totals', type: 'table' }), panel({ id: 'ops', options: { series: ['read_iops'] } })]
    expect(normalizeDashboardConfig({ version: 2, tabs: [{ id: 'a', label: 'A', panels }] }).tabs[0]?.panels).toHaveLength(3)
  })
  it('保留现有布局并补齐独立累计量和 IOPS', () => {
    const old = { version: 2, tabs: [{ id: 'custom', label: '我的指标', panels: [panel()] }] }
    const migrated = normalizeDashboardConfig(old)
    expect(migrated.tabs[0]?.panels[0]?.grid).toEqual(old.tabs[0]?.panels[0]?.grid)
    expect(migrated.tabs[0]?.label).toBe('我的指标')
    expect(migrated.tabs.flatMap(t => t.panels).map(p => p.options?.ioView)).toEqual(['speed', 'totals', 'iops'])
    expect(normalizeDashboardConfig(migrated)).toEqual(migrated)
  })

  it('已迁移看板中用户删除的面板不会被重新添加', () => {
    const config = normalizeDashboardConfig({ version: 2, tabs: [{ id: 'a', label: 'A', panels: [panel()] }] })
    const edited = { ...config, tabs: config.tabs.map(t => ({ ...t, panels: t.panels.slice(0, 1) })) }
    expect(normalizeDashboardConfig(edited).tabs[0]?.panels).toHaveLength(1)
  })
})
