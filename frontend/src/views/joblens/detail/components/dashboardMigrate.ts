/**
 * dashboardMigrate - 把任意历史 dashboard config 归一化为 v2 tabs 结构
 *
 * 迁移规则:
 *  1. raw 已是 v2(含合法 tabs 数组)→ 最小校验后原样返回
 *  2. raw 是 v1(含 panels 数组)→ 按 panel.type / metric.collector 分组:
 *     - type==='ioheat' → IO Latency tab
 *     - type==='fsmeta' 或 collector==='fs_metadata' → FS Metadata tab
 *     - type==='fileio' → File IO tab
 *     - collector==='gpu' 或 type==='gpu' → GPU tab
 *     - 其余(cpumem/net/io-line 等)→ Resources tab
 *  3. raw 非法/空 → 返回 DEFAULT_DASHBOARD
 *
 * 任何异常都回退 DEFAULT_DASHBOARD,绝不抛错。
 * tab id 使用稳定标识(tab-resources/tab-gpu/tab-fileio/tab-io-latency/tab-fsmeta),保证 v1 多次迁移结果一致。
 */
import type { DashboardConfigV2, DashboardTab, PanelConfig } from '@/api/joblens'
import { DEFAULT_DASHBOARD } from './defaultDashboard'
import { ioPanelPresets, normalizeIoPanel } from '@/domain/ioPanels'

export function normalizeDashboardConfig(raw: unknown): DashboardConfigV2 {
  try {
    if (raw == null || typeof raw !== 'object') return cloneDefault()
    const obj = raw as Record<string, unknown>

    // 1. 已是 v2:含合法 tabs 数组 → 校验清理后返回
    if (Array.isArray(obj.tabs) && obj.tabs.length > 0) {
      return normalizeFullWidthPanels(migrateIoPanels(sanitizeV2(obj.tabs), obj.ioPanelVersion === 1))
    }

    // 2. v1:含 panels 数组 → 分组迁移
    if (Array.isArray(obj.panels)) {
      return normalizeFullWidthPanels(migrateIoPanels(migrateV1(obj.panels as PanelConfig[]), false))
    }

    // 3. 其他形态 → 默认
    return cloneDefault()
  } catch {
    return cloneDefault()
  }
}

/** 复合面板（GPU/File IO/热力图/FS Metadata）内部均为多图或多列表，12 列布局下必须占满整行。
 * 历史配置可能因编辑器在隐藏标签页中初始化而把坐标写成 x=11/w=1 等，刷新后表现为面板缩到最右侧；
 * 读取时统一修正为 x=0/w=12，保留 y/h。 */
const FULL_WIDTH_PANEL_TYPES = new Set<PanelConfig['type']>(['gpu', 'fileio', 'ioheat', 'fsmeta'])

function normalizeFullWidthPanels(config: DashboardConfigV2): DashboardConfigV2 {
  return {
    ...config,
    tabs: config.tabs.map(tab => ({
      ...tab,
      panels: tab.panels.map(panel => {
        if (!FULL_WIDTH_PANEL_TYPES.has(panel.type)) return panel
        const grid = panel.grid ?? { x: 0, y: 0, w: 12, h: 8 }
        if (grid.x === 0 && grid.w === 12) return panel
        return { ...panel, grid: { ...grid, x: 0, w: 12 } }
      }),
    })),
  }
}

function migrateIoPanels(config: DashboardConfigV2, alreadyMigrated: boolean): DashboardConfigV2 {
  const tabs = config.tabs.map(tab => ({ ...tab, panels: tab.panels.map(normalizeIoPanel) }))
  const panels = tabs.flatMap(tab => tab.panels)
  const target = tabs.find(tab => tab.panels.some(panel => panel.metric.output === 'job_io'))
  if (!alreadyMigrated && target) {
    let y = Math.max(0, ...target.panels.map(panel => panel.grid.y + panel.grid.h))
    for (const preset of ioPanelPresets.filter(p => p.view === 'totals' || p.view === 'iops')) {
      if (panels.some(panel => panel.options?.ioView === preset.view)) continue
      const baseId = `io-${preset.view}`
      let id = baseId
      while (panels.some(panel => panel.id === id)) id += '-migrated'
      const panel: PanelConfig = {
        id, title: preset.name, type: preset.type,
        grid: { x: 0, y, w: 6, h: 5 },
        metric: { collector: 'new_io_usage', output: 'job_io' },
        options: { ioView: preset.view, unit: preset.unit, series: [...preset.series] },
      }
      target.panels.push(panel)
      panels.push(panel)
      y += 5
    }
  }
  return { ...config, ioPanelVersion: 1, tabs }
}

/** 深拷贝默认配置,避免外部污染常量 */
function cloneDefault(): DashboardConfigV2 {
  return JSON.parse(JSON.stringify(DEFAULT_DASHBOARD))
}

/** 校验并清理 v2 tabs,保证每个 tab 的 id/label/panels 字段存在 */
function sanitizeV2(rawTabs: unknown[]): DashboardConfigV2 {
  const tabs: DashboardTab[] = []
  for (const t of rawTabs) {
    if (!t || typeof t !== 'object') continue
    const tab = t as Record<string, unknown>
    const panels = Array.isArray(tab.panels) ? (tab.panels as PanelConfig[]) : []
    tabs.push({
      id: typeof tab.id === 'string' && tab.id ? tab.id : `tab-${tabs.length}`,
      label: typeof tab.label === 'string' && tab.label ? tab.label : `Tab ${tabs.length + 1}`,
      panels,
    })
  }
  if (tabs.length === 0) return cloneDefault()
  return { version: 2, tabs }
}

/** v1 panels → v2 五 tab(按 type/collector 分组,贴合默认配置) */
function migrateV1(panels: PanelConfig[]): DashboardConfigV2 {
  const resources: PanelConfig[] = []
  const gpu: PanelConfig[] = []
  const fileio: PanelConfig[] = []
  const ioLatency: PanelConfig[] = []
  const fsmeta: PanelConfig[] = []

  for (const p of panels) {
    if (!p || typeof p !== 'object' || !p.metric) continue
    if (p.type === 'ioheat') {
      ioLatency.push(p)
    } else if (p.type === 'fsmeta' || p.metric.collector === 'fs_metadata') {
      fsmeta.push(p)
    } else if (p.type === 'fileio') {
      fileio.push(p)
    } else if (p.metric.collector === 'gpu' || p.type === 'gpu') {
      gpu.push(p)
    } else {
      resources.push(p)
    }
  }

  const tabs: DashboardTab[] = []
  if (resources.length > 0) tabs.push({ id: 'tab-resources', label: 'Resources', panels: resources })
  if (gpu.length > 0) tabs.push({ id: 'tab-gpu', label: 'GPU', panels: gpu })
  if (fileio.length > 0) tabs.push({ id: 'tab-fileio', label: 'File IO', panels: fileio })
  if (ioLatency.length > 0) tabs.push({ id: 'tab-io-latency', label: 'IO Latency', panels: ioLatency })
  if (fsmeta.length > 0) tabs.push({ id: 'tab-fsmeta', label: 'FS Metadata', panels: fsmeta })

  if (tabs.length === 0) return cloneDefault()
  return { version: 2, tabs }
}
