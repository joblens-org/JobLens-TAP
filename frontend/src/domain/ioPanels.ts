import type { CollectorOutput, PanelConfig } from '@/api/types'

export type IoView = 'files' | 'speed' | 'totals' | 'iops'
export type MetricUnit = CollectorOutput['unit'] | 'ops_per_sec' | 'MiB'

interface IoPreset {
  readonly view: IoView
  readonly name: string
  readonly type: PanelConfig['type']
  readonly unit: MetricUnit
  readonly series: readonly string[]
}

/** 同一采集结果的不同展示视图，不能把不同量纲混到同一坐标轴。 */
export const ioPanelPresets: readonly IoPreset[] = [
  { view: 'files', name: 'File IO', type: 'fileio', unit: 'bytes', series: [] },
  { view: 'speed', name: 'IO Speed (VFS)', type: 'line', unit: 'bytes_per_sec', series: ['read_speed', 'write_speed'] },
  { view: 'totals', name: 'IO Total', type: 'table', unit: 'bytes', series: ['read_bytes_total', 'write_bytes_total'] },
  { view: 'iops', name: 'IOPS (System Calls)', type: 'line', unit: 'ops_per_sec', series: ['read_iops', 'write_iops'] },
]

export function resolveIoView(panel: PanelConfig): IoPreset | undefined {
  if (panel.metric.output !== 'job_io') return undefined
  const configured = ioPanelPresets.find(p => p.view === panel.options?.ioView)
  if (configured) return configured
  const selected = panel.options?.series
  if (Array.isArray(selected) && selected.length > 0) {
    const matching = ioPanelPresets.find(p => selected.every(key => p.series.includes(key)))
    if (matching) return matching
  }
  const view = panel.type === 'fileio' || /^(文件\s*IO|File IO)$/i.test(panel.title)
    ? 'files' : panel.type === 'table' ? 'totals' : 'speed'
  return ioPanelPresets.find(p => p.view === view)
}

/** 只修正 IO 展示语义，保留用户的标题、位置和尺寸。 */
export function normalizeIoPanel(panel: PanelConfig): PanelConfig {
  if (panel.metric.collector === 'io') {
    return normalizeIoPanel({ ...panel, metric: { ...panel.metric, collector: 'new_io_usage' } })
  }
  if (panel.metric.output === 'job_io_latency') return { ...panel, type: 'ioheat' }
  const preset = resolveIoView(panel)
  if (!preset) return panel
  const selected = panel.options?.series
  const series = Array.isArray(selected)
    ? preset.series.filter(key => selected.includes(key)) : [...preset.series]
  return {
    ...panel, type: preset.type,
    options: {
      ...panel.options, ioView: preset.view, unit: preset.unit,
      series: series.length > 0 ? series : [...preset.series],
    },
  }
}

export interface PanelLibraryItem {
  readonly key: string
  readonly output: string
  readonly name: string
  readonly type: PanelConfig['type']
  readonly unit: MetricUnit
  readonly options: Record<string, unknown>
}

export function panelLibraryItems(collector: string, outputs: CollectorOutput[]): PanelLibraryItem[] {
  if (collector === 'io') return []
  return outputs.flatMap<PanelLibraryItem>(output => {
    if (output.key === 'job_io') {
      return ioPanelPresets
        .map(p => ({ key: `${output.key}-${p.view}`, output: output.key, name: p.name,
          type: p.type, unit: p.unit, options: { ioView: p.view, unit: p.unit, series: [...p.series] } }))
    }
    const type = output.key === 'job_io_latency' ? 'ioheat' : collector === 'gpu' ? 'gpu'
      : collector === 'fs_metadata' ? 'fsmeta' : 'line'
    return [{ key: output.key, output: output.key, name: output.name, type,
      unit: output.unit, options: { unit: output.unit } }]
  })
}

export function ioSeriesKeys(keys: string[], panel: PanelConfig): string[] {
  const preset = resolveIoView(panel)
  const allowed = panel.options?.series
  return keys.filter(key => (!preset || preset.series.includes(key))
    && (!Array.isArray(allowed) || allowed.includes(key)))
}

export function metricUnitSuffix(unit: MetricUnit, power = 0): string {
  const bytes = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'][power] ?? 'B'
  switch (unit) {
    case 'bytes': return bytes
    case 'bytes_per_sec': return `${bytes}/s`
    case 'ops_per_sec': return 'ops/s'
    case 'count': return 'count'
    case 'percent': return '%'
    // 显式 MiB：数据原始数值已是 MiB（overview mem_mb 契约），恒定后缀不做 1024 幂缩放
    case 'MiB': return 'MiB'
  }
}
