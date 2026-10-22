import { describe, expect, it } from 'vitest'
import { normalizeDashboardConfig } from '@/views/joblens/detail/components/dashboardMigrate'
import type { DashboardConfigV2, PanelConfig } from '@/api/joblens'

function panel(type: PanelConfig['type'], grid: PanelConfig['grid'], id = type): PanelConfig {
  return {
    id,
    type,
    title: id,
    grid,
    metric: { collector: type === 'gpu' ? 'gpu' : 'new_io_usage', output: 'job_gpu' },
  }
}

function configWith(panels: PanelConfig[]): DashboardConfigV2 {
  return { version: 2, tabs: [{ id: 'tab-gpu', label: 'GPU', panels }] }
}

describe('normalizeDashboardConfig full-width panels', () => {
  it('修正历史配置中缩到最右侧的 GPU 面板坐标', () => {
    const config = normalizeDashboardConfig(configWith([
      panel('gpu', { x: 11, y: 0, w: 1, h: 8 }),
    ]))
    expect(config.tabs[0]?.panels[0]?.grid).toEqual({ x: 0, y: 0, w: 12, h: 8 })
  })

  it('File IO / 热力图 / FS Metadata 同样保持整行宽度', () => {
    const config = normalizeDashboardConfig(configWith([
      panel('fileio', { x: 8, y: 0, w: 4, h: 10 }),
      panel('ioheat', { x: 6, y: 0, w: 6, h: 9 }),
      panel('fsmeta', { x: 3, y: 0, w: 2, h: 12 }),
    ]))
    expect(config.tabs[0]?.panels.map(p => p.grid)).toEqual([
      { x: 0, y: 0, w: 12, h: 10 },
      { x: 0, y: 0, w: 12, h: 9 },
      { x: 0, y: 0, w: 12, h: 12 },
    ])
  })

  it('普通折线面板的用户布局不受影响', () => {
    const config = normalizeDashboardConfig(configWith([
      panel('line', { x: 6, y: 4, w: 6, h: 5 }),
    ]))
    expect(config.tabs[0]?.panels[0]?.grid).toEqual({ x: 6, y: 4, w: 6, h: 5 })
  })

  it('v1 迁移后的 GPU 面板也归一化为整行', () => {
    const config = normalizeDashboardConfig({
      version: 1,
      panels: [
        {
          id: 'gpu', type: 'gpu', title: 'GPU',
          grid: { x: 8, y: 0, w: 4, h: 8 },
          metric: { collector: 'gpu', output: 'job_gpu' },
        },
      ],
    })
    expect(config.tabs[0]?.panels[0]?.grid).toEqual({ x: 0, y: 0, w: 12, h: 8 })
  })
})
