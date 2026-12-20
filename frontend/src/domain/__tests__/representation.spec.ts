import { describe, expect, it } from 'vitest'
import {
  diffCumulativeHist,
  hasAnyValue,
  histogramRows,
  isPairedBand,
  latestNonNull,
  latestSnapshot,
  modeBadgeText,
  seriesValues,
  splitPairedBand,
  zipPairedBand,
} from '../representation'

describe('isPairedBand（v2 成对 band 叶子判定）', () => {
  it('识别按桶位置成对的 {min,max} 数组', () => {
    expect(isPairedBand([{ min: 1, max: 2 }, null, { min: null, max: null }])).toBe(true)
  })

  it('数字数组（raw 采样）不是 band', () => {
    expect(isPairedBand([1, 2, null])).toBe(false)
  })

  it('空数组 / 非数组 / 旧平行数组形态不是 band', () => {
    expect(isPairedBand([])).toBe(false)
    expect(isPairedBand(null)).toBe(false)
    expect(isPairedBand('junk')).toBe(false)
    expect(isPairedBand({ min: [1], max: [2] })).toBe(false)
  })

  it('malformed 混合输入（数字与对象混排）不判为 band', () => {
    expect(isPairedBand([1, { min: 1, max: 2 }])).toBe(false)
    expect(isPairedBand([{ min: 'x', max: 2 }])).toBe(false)
  })
})

describe('zipPairedBand / splitPairedBand（v1 双实体 → 成对；成对 → 渲染解包）', () => {
  it('v1 min/max 两条实体数组 zip 成同桶成对字段', () => {
    expect(zipPairedBand([1, null, 3], [2, 4, null])).toEqual([
      { min: 1, max: 2 },
      { min: null, max: 4 },
      { min: 3, max: null },
    ])
  })

  it('长度不齐时缺失一侧按 null（不抛异常）', () => {
    expect(zipPairedBand([1], [2, 5])).toEqual([{ min: 1, max: 2 }, { min: null, max: 5 }])
  })

  it('split 强制同 null 同步：任一侧缺样本则两边界同断（stack 填充不桥接的前置条件）', () => {
    const split = splitPairedBand([{ min: 1, max: 2 }, { min: null, max: 5 }, { min: 3, max: null }])
    expect(split.min).toEqual([1, null, null])
    expect(split.max).toEqual([2, null, null])
  })

  it('全 null 指标（malformed：整段无样本）解包后仍全 null，不抛异常', () => {
    const split = splitPairedBand([null, null, null])
    expect(split.min).toEqual([null, null, null])
    expect(split.max).toEqual([null, null, null])
  })
})

describe('latestSnapshot / latestNonNull / seriesValues / hasAnyValue（快照面板读数）', () => {
  it('last-sample 数组取尾部第一个非 null 样本', () => {
    expect(latestSnapshot([1, 2, null, null])).toBe(2)
    expect(latestSnapshot([null, null])).toBeNull()
    expect(latestSnapshot(undefined)).toBeNull()
    expect(latestSnapshot([5])).toBe(5)
  })

  it('latestNonNull 支持非数字快照（alive / source 字符串）', () => {
    expect(latestNonNull([true, null, null])).toBe(true)
    expect(latestNonNull(['proc', null, 'ephemeral'])).toBe('ephemeral')
    expect(latestNonNull([null, null])).toBeNull()
  })

  it('seriesValues 解 raw 数组 / 成对 band / 旧 v1 平行数组三种叶子', () => {
    expect(seriesValues([1, null, 3])).toEqual([1, null, 3])
    expect(seriesValues([{ min: 1, max: 2 }, null])).toEqual([2, null])
    expect(seriesValues({ min: [1, null], max: [2, 3] })).toEqual([2, 3])
    expect(seriesValues('junk')).toEqual([])
    expect(seriesValues(undefined)).toEqual([])
  })

  it('快照载荷某指标为 null 时读数不崩溃（last-sample 消费）', () => {
    const payload = {
      ops: {
        open: { calls: [5, 7, null], errors: [null, null] },
        close: { calls: [null, null], errors: [null, null] },
      },
    }
    expect(latestSnapshot(seriesValues(payload.ops.open.calls))).toBe(7)
    expect(latestSnapshot(seriesValues(payload.ops.open.errors))).toBeNull()
    expect(latestSnapshot(seriesValues(payload.ops.close.calls))).toBeNull()
  })

  it('hasAnyValue 把全 null 数组判为无数据', () => {
    expect(hasAnyValue([null, null])).toBe(false)
    expect(hasAnyValue([null, 1])).toBe(true)
    expect(hasAnyValue([])).toBe(false)
  })
})

describe('histogramRows（task-1 结论：CUMULATIVE，按表示分叉）', () => {
  const cumulative = [[10, 10], [12, 10], [15, 12]]

  it('raw：保留 diffCumulativeHist 差分路径，负差分按计数器重置钳 0', () => {
    expect(histogramRows(cumulative, 'raw', 2)).toEqual([[2, 0], [3, 2]])
    expect(diffCumulativeHist([[5, 5], [3, 4]], 2)).toEqual([[0, 0]])
  })

  it('raw：单行无可差分 → 空输出（(d).4c null 语义：不冒充累积原值显示）', () => {
    expect(histogramRows([[10, 10]], 'raw')).toEqual([])
    expect(diffCumulativeHist([], 2)).toEqual([])
  })

  it('raw：容忍 null 行（桶缺样本），前驱或当前为 null 的行输出 null 不参与差分', () => {
    expect(diffCumulativeHist([null, [5, 5], [6, 7], null, [8, 9]], 2)).toEqual([null, [1, 2], null, null])
  })

  it('raw：前导 null（首个观测桶之前）不产生伪增量——增量拉取满量程尖峰回归', () => {
    const withLeadingNulls: (number[] | null)[] = [null, null, [2, 4], [3, 6], [5, 9]]
    expect(histogramRows(withLeadingNulls, 'raw', 2)).toEqual([null, null, [1, 2], [2, 3]])
  })

  it('bucket：后端已 delta-merged，前端不得二次差分（原样消费）', () => {
    const bucketRows: (number[] | null)[] = [[2, 0], null, [3, 2]]
    expect(histogramRows(bucketRows, 'bucket', 2)).toEqual([[2, 0], null, [3, 2]])
  })

  it('bucket：行按 bucketCount 截断（64 桶源 → 48 桶显示）', () => {
    const long = [Array.from({ length: 64 }, (_, i) => i)]
    const rows = histogramRows(long, 'bucket', 48)
    expect(rows[0]).toHaveLength(48)
  })
})

describe('modeBadgeText（图卡角落模式徽标）', () => {
  it('v1 / 缺省 / 未知 resolution → RAW', () => {
    expect(modeBadgeText(undefined)).toBe('RAW')
    expect(modeBadgeText({ points: 500 })).toBe('RAW')
    expect(modeBadgeText({ representation: 'raw' })).toBe('RAW')
  })

  it('bucket 表示 → BUCKET(宽度)，整秒折叠为秒', () => {
    expect(modeBadgeText({ representation: 'bucket', bucket_width_ms: 30000 })).toBe('BUCKET(30s)')
    expect(modeBadgeText({ representation: 'bucket', bucket_width_ms: 1500 })).toBe('BUCKET(1500ms)')
  })

  it('bucket 但缺桶宽 → 仅 BUCKET（不显示 undefined）', () => {
    expect(modeBadgeText({ representation: 'bucket' })).toBe('BUCKET')
    expect(modeBadgeText({ representation: 'bucket', bucket_width_ms: null })).toBe('BUCKET')
  })
})
