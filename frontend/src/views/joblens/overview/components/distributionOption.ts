/**
 * buildDistributionOption - 总览分布面板的水平条形 option（纯函数）。
 *
 * 输入 NameCount[] 为 count 降序（cluster_overview top20 契约）。
 * ECharts category 轴索引 0 渲染在最下方，故 name/count 同步倒序写入，
 * 使最大计数条显示在最上方。label 直接显示数值。
 */
import type { EChartsOption } from 'echarts'

import type { NameCount } from '@/api/joblens'
import { CHART_DEFAULT_COLORS } from '@/utils/constants'

export function buildDistributionOption(data: NameCount[]): EChartsOption {
  const names = data.map((item) => item.name)
  const counts = data.map((item) => item.count)
  return {
    color: CHART_DEFAULT_COLORS,
    tooltip: { trigger: 'item', formatter: '{b}: {c}' },
    grid: { left: 8, right: 32, top: 8, bottom: 8, containLabel: true },
    xAxis: {
      type: 'value',
      min: 0,
      splitLine: { show: true, lineStyle: { color: '#f0f0f0' } },
    },
    yAxis: {
      type: 'category',
      data: [...names].reverse(),
      axisLabel: { hideOverlap: true },
    },
    series: [
      {
        name: 'count',
        type: 'bar',
        data: [...counts].reverse(),
        barMaxWidth: 14,
        label: { show: true, position: 'right' },
      },
    ],
  }
}
