/**
 * 时序降采样（无 Vue 依赖，可单测）。
 * 中规模数据渲染前降采样，避免主线程阻塞。渲染器保持 ECharts。
 */

/**
 * LTTB (Largest-Triangle-Three-Buckets) 降采样。
 * 保留首尾点，按三角形面积最大化选取每桶代表点，保形性优于等距抽样。
 * threshold < 3 或点数不超过 threshold 时返回原数组。
 */
export function lttb(points: [number, number][], threshold: number): [number, number][] {
  const n = points.length
  if (threshold >= n || threshold < 3) return points

  const sampled: [number, number][] = []
  const bucketSize = (n - 2) / (threshold - 2)
  let a = 0
  sampled.push(points[0])

  for (let i = 0; i < threshold - 2; i++) {
    const avgRangeStart = Math.floor((i + 1) * bucketSize) + 1
    const avgRangeEnd = Math.min(Math.floor((i + 2) * bucketSize) + 1, n)
    const avgRangeLen = avgRangeEnd - avgRangeStart
    let avgX = 0
    let avgY = 0
    for (let j = avgRangeStart; j < avgRangeEnd; j++) {
      avgX += points[j][0]
      avgY += points[j][1]
    }
    avgX /= avgRangeLen || 1
    avgY /= avgRangeLen || 1

    const rangeOffs = Math.floor(i * bucketSize) + 1
    const rangeTo = Math.floor((i + 1) * bucketSize) + 1
    const paX = points[a][0]
    const paY = points[a][1]
    let maxArea = -1
    let nextA = rangeOffs
    for (let j = rangeOffs; j < rangeTo; j++) {
      const area = Math.abs(
        (paX - avgX) * (points[j][1] - paY) - (paX - points[j][0]) * (avgY - paY)
      ) * 0.5
      if (area > maxArea) {
        maxArea = area
        nextA = j
      }
    }
    sampled.push(points[nextA])
    a = nextA
  }

  sampled.push(points[n - 1])
  return sampled
}

/**
 * MinMax 降采样：每桶保留最小值与最大值点，突出峰谷。
 */
export function minmax(points: [number, number][], buckets: number): [number, number][] {
  const n = points.length
  if (buckets >= n || buckets < 1) return points
  const bucketSize = Math.ceil(n / buckets)
  const out: [number, number][] = []
  for (let i = 0; i < n; i += bucketSize) {
    const slice = points.slice(i, i + bucketSize)
    let min = slice[0]
    let max = slice[0]
    for (const p of slice) {
      if (p[1] < min[1]) min = p
      if (p[1] > max[1]) max = p
    }
    if (min[0] <= max[0]) {
      out.push(min)
      if (max !== min) out.push(max)
    } else {
      out.push(max)
      if (max !== min) out.push(min)
    }
  }
  return out
}

/** 简单时序段（timestamp[] + 标量 value[]） */
export interface ScalarSeries {
  timestamp: string[]
  value: number[]
}

/**
 * 面板渲染前调用：点数 > targetPoints 时用 LTTB 降采样，否则原样返回。
 * 以数组下标为 x 轴构造 LTTB 输入，映射回 timestamp/value。
 */
export function downsampleSeries(series: ScalarSeries, targetPoints: number): ScalarSeries {
  const n = series.value.length
  if (n <= targetPoints || targetPoints < 3) return series
  const pts: [number, number][] = series.value.map((v, i) => [i, v])
  const sampled = lttb(pts, targetPoints)
  return {
    timestamp: sampled.map(([i]) => series.timestamp[i]),
    value: sampled.map(([, v]) => v),
  }
}
