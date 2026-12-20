import { expect, it } from 'vitest'
import { cropPayloadToWindow, filterPayload } from '../detailSplice'

const base = Date.parse('2026-09-14T10:00:00Z')
const at = (offset: number) => new Date(base + offset).toISOString()

function sample() {
  return {
    timestamp: [at(0), at(60_000), at(120_000), at(180_000), at(240_000)],
    value: [1, 2, 3, 4, 5],
    meta: { leaf: [10, 20, 30, 40, 50], name: 'cpu' },
  }
}

it('时间窗完全覆盖时返回原引用', () => {
  const payload = sample()
  expect(cropPayloadToWindow(payload, { start: base, end: base + 240_000 })).toBe(payload)
})

it('裁剪头部与尾部，对齐字段同步切片', () => {
  const payload = sample()
  const cropped = cropPayloadToWindow(payload, { start: base + 60_000, end: base + 180_000 })
  expect(cropped).not.toBe(payload)
  expect(cropped.timestamp).toEqual([at(60_000), at(120_000), at(180_000)])
  expect(cropped.value).toEqual([2, 3, 4])
  expect(cropped.meta).toEqual({ leaf: [20, 30, 40], name: 'cpu' })
})

it('窗口外全部裁掉时保留空轴与空对齐字段', () => {
  const cropped = cropPayloadToWindow(sample(), { start: base + 3_600_000, end: base + 7_200_000 })
  expect(cropped.timestamp).toEqual([])
  expect(cropped.value).toEqual([])
})

it('与 filterPayload 同谓词的结果一致', () => {
  const keep = { start: base + 30_000, end: base + 200_000 }
  const payload = sample()
  expect(cropPayloadToWindow(payload, keep)).toEqual(filterPayload(payload, ts => {
    const ms = Date.parse(ts)
    return ms >= keep.start && ms <= keep.end
  }))
})

it('嵌套带自有轴的字段按各自轴裁剪', () => {
  const payload = {
    timestamp: [at(0), at(60_000), at(120_000)],
    inner: { timestamp: [at(0), at(60_000)], value: [1, 2] },
  }
  const cropped = cropPayloadToWindow(payload, { start: base + 60_000, end: base + 120_000 })
  expect(cropped.timestamp).toEqual([at(60_000), at(120_000)])
  expect(cropped.inner).toEqual({ timestamp: [at(60_000)], value: [2] })
})

it('空轴原样返回', () => {
  const payload = { timestamp: [] as string[], value: [] as number[] }
  expect(cropPayloadToWindow(payload, { start: 0, end: 1 })).toBe(payload)
})
