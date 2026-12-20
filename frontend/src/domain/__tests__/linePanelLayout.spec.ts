import { expect, it } from 'vitest'
import { linePanelLayout } from '../linePanelLayout'

it('滚动图例与动态纵轴标签各自保留布局空间', () => {
  const layout = linePanelLayout([
    'send_rate (min)',
    'send_rate (max)',
    'recv_rate (min)',
    'recv_rate (max)',
  ])

  expect(layout.legend).toMatchObject({
    type: 'scroll',
    left: 12,
    right: 12,
    top: 0,
  })
  expect(layout.grid).toMatchObject({
    left: 12,
    right: 12,
    top: 48,
    containLabel: true,
  })
})
