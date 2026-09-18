import type { InjectionKey, Ref } from 'vue'

export type DetailTimeRange = readonly [number, number]
export const detailTimeRangeKey: InjectionKey<Readonly<Ref<DetailTimeRange>>> = Symbol('detail-time-range')
/** 图表内滑选时间范围的写入入口（由详情页 provide，避免逐层 emit）。 */
export const detailTimeSelectKey: InjectionKey<(range: DetailTimeRange) => void> = Symbol('detail-time-select')

export function liveTimeRange(now: number, start?: number): DetailTimeRange {
  const end = Math.floor(now / 1000) * 1000
  return [Math.max(end - 3600000, Math.min(start ?? end - 3600000, end - 1000)), end]
}

/** 图表滑选的最小有效跨度：低于该值视为误触，不触发任何查询。 */
export const MIN_SELECTION_SPAN_MS = 2000

/**
 * 归一化图表滑选得到的时间范围（epoch 毫秒）：
 * - 反向拖动取 min/max；
 * - 整秒对齐（floor 起点 / ceil 终点），与时间选择器的秒级 value-format 一致，
 *   保证回填后 pickerRange 与最终查询区间不产生亚秒漂移；
 * - 裁剪到当前可视窗口（滑选只能落在轴范围内，这里是防御性 clamp）；
 * - 跨度过小、非法、或与当前窗口相同（拖满全宽）返回 null，调用方跳过冗余查询。
 */
export function normalizeSelectedRange(
  picked: readonly [number, number],
  bounds: DetailTimeRange,
  minSpanMs: number = MIN_SELECTION_SPAN_MS,
): DetailTimeRange | null {
  const lo = Math.min(picked[0], picked[1])
  const hi = Math.max(picked[0], picked[1])
  if (!Number.isFinite(lo) || !Number.isFinite(hi)) return null
  const start = Math.max(bounds[0], Math.floor(lo / 1000) * 1000)
  const end = Math.min(bounds[1], Math.ceil(hi / 1000) * 1000)
  if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start) return null
  if (end - start < minSpanMs) return null
  if (start <= bounds[0] && end >= bounds[1]) return null
  return [start, end]
}
