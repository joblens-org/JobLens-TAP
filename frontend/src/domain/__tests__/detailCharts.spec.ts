import { describe, expect, it } from 'vitest'
import { alignBucketWidthMs, buildChartRequests, panelMetrics, type ChartPanelSpec } from '../detailCharts'

const base = { from: '2026-09-12T00:00:00Z', to: '2026-09-12T01:00:00Z', targetPoints: 120 }
const panel = (id: string, output: string, series?: readonly string[], section = 'resources'): ChartPanelSpec => ({
  id,
  output,
  section,
  ...(series ? { options: { series } } : {}),
})

describe('buildChartRequests', () => {
  it('collapses duplicate outputs across panels into a single chart', () => {
    const { charts, outputs } = buildChartRequests({
      ...base,
      panels: [
        panel('io', 'job_io', ['read_speed', 'write_speed'], 'fileio'),
        panel('io-totals', 'job_io', ['read_bytes_total'], 'fileio'),
        panel('io-iops', 'job_io', ['write_iops', 'read_speed'], 'fileio'),
        panel('cpu', 'job_cpu'),
      ],
    })
    expect(charts).toHaveLength(2)
    expect(outputs).toEqual(['job_io', 'job_cpu'])
    const io = charts.find(chart => 'job_io' in chart.outputs)
    expect(io?.outputs).toEqual({ job_io: 'fileio' })
    expect(io?.metrics).toEqual(['read_speed', 'write_speed', 'read_bytes_total', 'write_iops'])
    const cpu = charts.find(chart => 'job_cpu' in chart.outputs)
    expect(cpu?.metrics).toBeUndefined()
  })

  it('derives a positive whole-second bucket width from span and target points', () => {
    const chart = buildChartRequests({ ...base, panels: [panel('cpu', 'job_cpu')] }).charts[0]
    expect(chart.bucket_width_ms).toBe(30000)
    expect(Number.isInteger(chart.bucket_width_ms)).toBe(true)
    expect((chart.bucket_width_ms ?? 0) % 1000).toBe(0)
    expect(chart.bucket_width_ms ?? 0).toBeGreaterThan(0)
    expect(chart.target_points).toBe(120)
    expect(chart.from).toBe(base.from)
    expect(chart.to).toBe(base.to)
  })

  it('rounds non-whole-second widths up to the next second and clamps to 1000ms', () => {
    expect(alignBucketWidthMs(3600_000, 7)).toBe(515_000)
    expect(alignBucketWidthMs(95_000, 100)).toBe(1000)
    expect(alignBucketWidthMs(0, 100)).toBe(1000)
    expect(alignBucketWidthMs(3600_000, 7) % 1000).toBe(0)
  })

  it('defaults to auto mode and forces raw when the raw switch is on', () => {
    const auto = buildChartRequests({ ...base, panels: [panel('cpu', 'job_cpu')] }).charts[0]
    expect(auto.mode).toBe('auto')
    const raw = buildChartRequests({ ...base, panels: [panel('cpu', 'job_cpu')], mode: 'raw' }).charts[0]
    expect(raw.mode).toBe('raw')
    expect(raw.bucket_width_ms).toBe(auto.bucket_width_ms)
  })

  it('gives every chart a stable, unique chart_id derived from its panel ids', () => {
    const first = buildChartRequests({ ...base, panels: [panel('b', 'job_b'), panel('a', 'job_a'), panel('a2', 'job_a')] })
    const second = buildChartRequests({ ...base, panels: [panel('a2', 'job_a'), panel('b', 'job_b'), panel('a', 'job_a')] })
    const ids = (assembly: ReturnType<typeof buildChartRequests>) => assembly.charts.map(chart => chart.chart_id).sort()
    expect(ids(first)).toEqual(ids(second))
    expect(ids(first)).toEqual(['job_a:a+a2', 'job_b:b'])
    expect(new Set(ids(first)).size).toBe(first.charts.length)
  })

  it('reads informational metrics only from string series entries', () => {
    expect(panelMetrics({ id: 'x', output: 'job_x', section: 'resources', options: { series: ['a', 1, 'b'] } })).toEqual(['a', 'b'])
    expect(panelMetrics({ id: 'x', output: 'job_x', section: 'resources' })).toEqual([])
  })
})

describe('detail merge ownership', () => {
  it('page assembly emits data-free descriptors so merging stays inside the stream composable', () => {
    const { charts } = buildChartRequests({
      ...base,
      panels: [
        panel('io', 'job_io', ['read_speed'], 'fileio'),
        panel('io-totals', 'job_io', ['write_speed'], 'fileio'),
      ],
    })
    expect(charts).toHaveLength(1)
    const descriptor = charts[0] as unknown as Record<string, unknown>
    // 页编排产物只含查询元数据；payload/series/data/entities 一出现即说明
    // 页层重新承担了合并职责（回归即在此断言上暴露）。
    for (const key of ['payload', 'series', 'data', 'entities']) {
      expect(descriptor).not.toHaveProperty(key)
    }
    expect(descriptor.outputs).toEqual({ job_io: 'fileio' })
    expect(descriptor.metrics).toEqual(['read_speed', 'write_speed'])
  })
})
