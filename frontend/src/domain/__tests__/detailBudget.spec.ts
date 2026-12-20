import { describe, expect, it } from 'vitest'
import { trimOutputToBudget } from '../detailBudget'
import type { DetailOutput, EntitySeries } from '../detailEntities'

const iso = (minutes: number) => new Date(Date.UTC(2026, 8, 12, 0, minutes)).toISOString()

/** 网格轴：count 个等分时间戳（模拟后端 raw 载荷的桶网格）。 */
function grid(startMinute: number, count: number, stepMinutes = 1): string[] {
  return Array.from({ length: count }, (_, index) => iso(startMinute + index * stepMinutes))
}

function entry(aggregation: 'min' | 'max' | 'raw', payload: Record<string, unknown>): EntitySeries {
  return {
    key: `job_gpu:${aggregation}`,
    entity: { collector: 'gpu', cluster: 'c', host: 'gpu036' },
    aggregation,
    payload: payload as EntitySeries['payload'],
  }
}

function output(entities: EntitySeries[]): DetailOutput {
  return { entities: Object.fromEntries(entities.map(item => [item.key, item])), statistics: {}, complete: true }
}

/** 只有观测点有数值、其余为 null 的序列（对齐后端 raw 网格形态）。 */
function sparse(times: readonly string[], observed: readonly number[], every: number): (number | null)[] {
  return times.map((_, index) => (index % every === 0 && index / every < observed.length ? observed[index / every] : null))
}

describe('trimOutputToBudget', () => {
  it('轴未超预算时原样返回（保留空桶位置）', () => {
    const times = grid(0, 10)
    const data = output([entry('min', { timestamp: times, value: { avg_gpu_util: sparse(times, [1, 2, 3, 4, 5], 2) } })])
    expect(trimOutputToBudget(data, 20)).toBe(data)
  })

  it('超预算但观测数足够时只丢空桶，历史观测全部保留且各实体轴一致', () => {
    const first = grid(0, 6, 10)
    const second = grid(60, 6, 10) // 与第一段不重合（模拟每轮请求窗口网格）
    const times = [...first, ...second]
    const min = entry('min', { timestamp: times, value: { avg_gpu_util: sparse(times, [10, 20, 30, 40, 50], 1) } })
    const max = entry('max', { timestamp: times, value: { avg_gpu_util: sparse(times, [11, 21, 31, 41, 51], 1) } })
    const raw = entry('raw', {
      timestamp: times,
      summary: { timestamp: times, gpu_count: 2 },
      devices: { GPU0: { timestamp: times, gpu_name: 'H100', gpu_util: sparse(times, [90, 91, 92, 93, 94], 1) } },
    })
    const trimmed = trimOutputToBudget(output([min, max, raw]), 8)
    const axes = Object.values(trimmed.entities).map(item => item.payload.timestamp)
    // 5 个观测点（第二段只有 5 个样本），三个实体必须是同一组时间戳
    expect(axes[0]).toHaveLength(5)
    for (const axis of axes) expect(axis).toEqual(axes[0])
    const minPayload = Object.values(trimmed.entities)[0]?.payload as Record<string, unknown>
    const series = (minPayload.value as Record<string, unknown>).avg_gpu_util as (number | null)[]
    expect(series.filter(value => value !== null)).toEqual([10, 20, 30, 40, 50])
  })

  it('观测数超预算时等距抽稀，保留首尾并覆盖整个窗口', () => {
    const times = grid(0, 40)
    const data = output([
      entry('raw', { timestamp: times, summary: { timestamp: times }, devices: { GPU0: { timestamp: times, gpu_util: times.map((_, index) => index) } } }),
    ])
    const trimmed = trimOutputToBudget(data, 10)
    const axis = Object.values(trimmed.entities)[0]?.payload.timestamp ?? []
    expect(axis).toHaveLength(10)
    expect(axis[0]).toBe(times[0])
    expect(axis[axis.length - 1]).toBe(times[times.length - 1])
    expect([...axis].sort()).toEqual(axis)
  })

  it('没有任何观测时原样返回（交给空态判断）', () => {
    const times = grid(0, 30)
    const data = output([entry('raw', { timestamp: times, devices: { GPU0: { timestamp: times, gpu_util: times.map(() => null) } } })])
    expect(trimOutputToBudget(data, 5)).toBe(data)
  })

  it('自有轴嵌套对象按自己的轴裁剪', () => {
    const times = grid(0, 20)
    const deviceTimes = grid(0, 20)
    const data = output([
      entry('raw', {
        timestamp: times,
        summary: { timestamp: times, gpu_count: 2 },
        devices: { GPU0: { timestamp: deviceTimes, gpu_util: deviceTimes.map((_, index) => (index % 4 === 0 ? index : null)) } },
      }),
    ])
    const trimmed = trimOutputToBudget(data, 25) // 轴 20 < 25 → no-op，先确认预算判定用并集
    expect(trimmed).toBe(data)
    const small = trimOutputToBudget(data, 6)
    const payload = Object.values(small.entities)[0]?.payload as Record<string, any>
    expect(payload.timestamp).toHaveLength(5)
    expect(payload.devices.GPU0.timestamp).toEqual(payload.timestamp)
  })
})
