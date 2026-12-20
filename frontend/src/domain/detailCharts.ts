/**
 * detailCharts — 详情页「页编排」的图级请求组装（todo #13）。
 *
 * 输入当前 tab 的面板描述，输出 useDetailStream 文档化的 v2 图级请求形状：
 * - 同一 output 被多个面板共享时折叠为一张图（chart_id 由参与面板 id 集合派生，
 *   跨请求稳定）；
 * - outputs 为 {output: section} 映射（section 与后端 registry 反查一致）；
 * - metrics 取自面板 options.series，仅信息性；
 * - bucket_width_ms 由窗口跨度 / 目标点数推导，并向上对齐到整秒——后端按
 *   epoch 毫秒对齐桶边界，非整秒桶宽会破坏前端回查窗口与后端桶轴的对齐契约；
 * - raw 开关 → mode:"raw"（后端 raw 模式忽略桶宽）。
 *
 * 纯函数、无 Vue / 网络依赖，供 index.vue 与 DebugView.vue 共用。
 */
import type { ChartRequestWire } from '@/api/detailStream'

/** 参与图组装的面板描述（与 PanelConfig 解耦，只取组装需要的字段）。 */
export interface ChartPanelSpec {
  readonly id: string
  readonly output: string
  readonly section: string
  /** 面板 options（含 series）；仅用于提取信息性 metrics。 */
  readonly options?: Readonly<Record<string, unknown>>
}

export interface ChartAssemblyInput {
  readonly panels: readonly ChartPanelSpec[]
  readonly from: string
  readonly to: string
  readonly targetPoints: number
  readonly mode?: 'auto' | 'raw'
}

export interface ChartAssembly {
  readonly charts: ChartRequestWire[]
  /** 去重后的 output 集合（与图表一一对应，便于调用方判空）。 */
  readonly outputs: readonly string[]
}

/** 面板 options.series 中的字符串序列名（非数组/非字符串项忽略）。 */
export function panelMetrics(panel: ChartPanelSpec): string[] {
  const series = panel.options?.series
  if (!Array.isArray(series)) return []
  return series.filter((item): item is string => typeof item === 'string')
}

/**
 * 由窗口跨度与目标点数推导桶宽（毫秒），并向上对齐到整秒：
 * width = max(1000, ceil(span / target / 1000) × 1000)。
 * - 向上取整保证桶数不超过 target_points；
 * - 1000ms 下限保证正整秒；位数/倒置跨度兜底为 1000ms。
 */
export function alignBucketWidthMs(spanMs: number, targetPoints: number): number {
  const target = Number.isFinite(targetPoints) ? Math.max(1, Math.floor(targetPoints)) : 1
  if (!Number.isFinite(spanMs) || spanMs <= 0) return 1000
  return Math.max(1000, Math.ceil(spanMs / target / 1000) * 1000)
}

/**
 * 组装 v2 图级请求：按 output 分组折叠重复面板，图内 metrics 去重保序。
 * chart_id = `${output}:${参与面板 id 升序拼接}`——同一配置下稳定，跨图唯一。
 */
export function buildChartRequests(input: ChartAssemblyInput): ChartAssembly {
  const mode = input.mode ?? 'auto'
  const bucketWidthMs = alignBucketWidthMs(Date.parse(input.to) - Date.parse(input.from), input.targetPoints)
  const groups = new Map<string, ChartPanelSpec[]>()
  for (const panel of input.panels) {
    const group = groups.get(panel.output)
    if (group) group.push(panel)
    else groups.set(panel.output, [panel])
  }
  const charts: ChartRequestWire[] = []
  for (const [output, group] of groups) {
    const first = group[0]
    if (!first) continue
    const metrics: string[] = []
    for (const panel of group) {
      for (const metric of panelMetrics(panel)) {
        if (!metrics.includes(metric)) metrics.push(metric)
      }
    }
    charts.push({
      chart_id: `${output}:${group.map(panel => panel.id).sort().join('+')}`,
      outputs: { [output]: first.section },
      ...(metrics.length ? { metrics } : {}),
      from: input.from,
      to: input.to,
      bucket_width_ms: bucketWidthMs,
      target_points: input.targetPoints,
      mode,
    })
  }
  return { charts, outputs: [...groups.keys()] }
}
