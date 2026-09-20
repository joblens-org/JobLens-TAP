import type { EChartsOption } from 'echarts'

export function linePanelLayout(legendData: readonly string[]): Pick<EChartsOption, 'legend' | 'grid'> {
  return {
    legend: {
      type: 'scroll',
      data: [...legendData],
      left: 12,
      right: 12,
      top: 0,
    },
    grid: {
      left: 12,
      right: 12,
      top: 48,
      bottom: 32,
      containLabel: true,
    },
  }
}
