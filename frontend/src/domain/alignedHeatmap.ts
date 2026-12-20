import type { CustomSeriesOption, HeatmapSeriesOption } from 'echarts'
import type { DetailTimeRange } from './detailTime'

/** 自定义矩形保留时延桶语义，同时让热力图使用与折线相同的连续时间轴。 */
export function alignedHeatmap(series: HeatmapSeriesOption, times: readonly number[], range: DetailTimeRange): CustomSeriesOption {
  return {
    name: series.name,
    type: 'custom',
    encode: { x: [0, 3], y: 1, tooltip: 2 },
    data: (series.data ?? []).flatMap(point => {
      if (!Array.isArray(point)) return []
      const index = Number(point[0])
      const time = times[index]
      if (time === undefined) return []
      const start = typeof point[3] === 'number' ? point[3] : time
      const end = typeof point[4] === 'number' ? point[4] : time
      return [[start, Number(point[1]), Number(point[2]), end, index]]
    }),
    renderItem: (_params, api) => {
      const time = Number(api.value(0))
      const bucket = Number(api.value(1))
      const left = api.coord([Math.max(time, range[0]), bucket - 0.5])
      const right = api.coord([Math.min(Number(api.value(3)), range[1]), bucket + 0.5])
      if (Number(api.value(3)) < range[0] || time > range[1]) return
      return {
        type: 'rect',
        shape: { x: Math.min(left[0], right[0]), y: Math.min(left[1], right[1]), width: Math.max(1, Math.abs(right[0] - left[0])), height: Math.abs(right[1] - left[1]) },
        style: { fill: String(api.visual('color')) },
      }
    },
  }
}
