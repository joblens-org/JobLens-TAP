type TimePoint = [number, number | null]

/** 用观测间隔的下中位数估计采样周期；超过两倍周期视为缺失，不插值或外推。 */
export function gapAwareLine(points: TimePoint[]): TimePoint[] {
  const observed = points.filter((point) => point[1] !== null)
  if (observed.length < 3) return points
  const intervals = observed.slice(1).map((point, index) => point[0] - observed[index][0])
  if (intervals.some(interval => interval <= 0 || !Number.isFinite(interval))) return points
  const sorted = [...intervals].sort((a, b) => a - b)
  const threshold = 2 * sorted[Math.floor((sorted.length - 1) / 2)]
  const result: TimePoint[] = []
  let previous: TimePoint | undefined
  let gap: TimePoint[] = []
  for (const point of points) {
    if (point[1] === null) {
      gap.push(point)
      continue
    }
    if (!previous) result.push(...gap)
    else if (point[0] - previous[0] > threshold) {
      // 保留真实空槽；不规则时间轴没有空槽时，只补断线标记，不补数值。
      result.push(...(gap.length ? gap : [[(previous[0] + point[0]) / 2, null] satisfies TimePoint]))
    }
    result.push(point)
    previous = point
    gap = []
  }
  return [...result, ...gap]
}
