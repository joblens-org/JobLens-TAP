import { afterEach, expect, it, vi } from 'vitest'
import { effectScope, nextTick, ref } from 'vue'
import { liveTimeRange, normalizeSelectedRange, jobMonitorRange } from '../detailTime'
import { useDetailTime } from '../../views/joblens/detail/composables/useDetailTime'

afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals() })

it.each(['STOP', 'RUNNING'])('作业从 %s 检测到 STOP 后停止自动刷新，但允许手动查询', async (initial) => {
  vi.useFakeTimers()
  vi.stubGlobal('document', { hidden: false })
  const scope = effectScope()
  const status = ref(initial)
  const refresh = vi.fn(async () => {})
  const cancel = vi.fn()
  const time = scope.run(() => useDetailTime(refresh, cancel, () => status.value))
  if (!time) throw new Error('Inactive scope')
  try {
    time.startPolling()
    await vi.advanceTimersByTimeAsync(10000)
    expect(refresh).toHaveBeenCalledTimes(initial === 'STOP' ? 0 : 1)
    status.value = 'STOP'
    await nextTick()
    const calls = refresh.mock.calls.length
    const frozen = [...time.range.value]
    expect(time.automatic.value).toBe(false)
    expect(cancel).not.toHaveBeenCalled()
    time.startPolling()
    await time.resume()
    await vi.advanceTimersByTimeAsync(30000)
    expect(refresh).toHaveBeenCalledTimes(calls)
    expect(time.range.value).toEqual(frozen)
    await time.select(['2026-09-13T10:00:00Z', '2026-09-13T11:00:00Z'])
    expect(refresh).toHaveBeenCalledTimes(calls + 1)
  } finally { scope.stop() }
})

it('滑动选择整秒对齐且不越出当前窗口', () => {
  const bounds = [1_700_000_000_000, 1_700_003_600_000] as const
  expect(normalizeSelectedRange([bounds[0] + 12_345, bounds[1] - 1_234], bounds)).toEqual([
    bounds[0] + 12_000,
    bounds[1] - 1_000,
  ])
  const t = bounds[0] + 600_000
  expect(normalizeSelectedRange([t + 60_000, t], bounds)).toEqual([t, t + 60_000])
  expect(normalizeSelectedRange([bounds[0] - 99_999, bounds[0] + 600_000], bounds)).toEqual([
    bounds[0],
    bounds[0] + 600_000,
  ])
})

it('误触、非法输入与拖满全宽不触发查询', () => {
  const bounds = [1_700_000_000_000, 1_700_003_600_000] as const
  expect(normalizeSelectedRange([bounds[0] + 1_000, bounds[0] + 1_500], bounds)).toBeNull()
  expect(normalizeSelectedRange([Number.NaN, bounds[0] + 60_000], bounds)).toBeNull()
  expect(normalizeSelectedRange([Number.POSITIVE_INFINITY, bounds[0] + 60_000], bounds)).toBeNull()
  expect(normalizeSelectedRange([bounds[0], bounds[1]], bounds)).toBeNull()
  expect(normalizeSelectedRange([bounds[0] - 99_999, bounds[1] + 99_999], bounds)).toBeNull()
})

it('最小跨度阈值可覆盖', () => {
  const bounds = [1_700_000_000_000, 1_700_003_600_000] as const
  const t = bounds[0] + 10_000
  expect(normalizeSelectedRange([t, t + 1_000], bounds)).toBeNull()
  expect(normalizeSelectedRange([t, t + 1_000], bounds, 1_000)).toEqual([t, t + 1_000])
})

it('自动窗口最多一小时，新作业从开始时间展示', () => {
  expect(liveTimeRange(7200000, 0)).toEqual([3600000, 7200000])
  expect(liveTimeRange(7200000, 7100000)).toEqual([7100000, 7200000])
})

it.each([
  ['2026-01-15T09:00:00Z', '2026-01-15T10:00:00Z'],
  ['2026-07-15T09:00:00Z', '2026-07-15T10:00:00Z'],
  ['2026-10-25T00:30:00Z', '2026-10-25T01:30:00Z'],
])('时间选择器回填并重新选择保留原窗口（%s 至 %s）', async (from, to) => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-10-01T12:00:00Z'))
  const scope = effectScope()
  const time = scope.run(() => useDetailTime(vi.fn(async () => {}), vi.fn()))
  if (!time) throw new Error('Inactive scope')
  try {
    await time.select([from, to])
    const original = [...time.range.value]
    expect(time.pickerRange.value.every(value => /[+-]\d{2}:\d{2}$/.test(value))).toBe(true)
    await time.select(time.pickerRange.value)
    expect(time.range.value).toEqual(original)
  } finally { scope.stop() }
})

it('监控首末时间换算为前后留白一秒且整秒对齐的固定窗口', () => {
  expect(jobMonitorRange('2026-05-03T23:20:03Z', '2026-05-04T00:30:00Z')).toEqual([
    Date.parse('2026-05-03T23:20:02Z'),
    Date.parse('2026-05-04T00:30:01Z'),
  ])
})

it('单点样本保持最小两秒跨度', () => {
  expect(jobMonitorRange('2026-05-03T23:20:03Z', '2026-05-03T23:20:03Z')).toEqual([
    Date.parse('2026-05-03T23:20:02Z'),
    Date.parse('2026-05-03T23:20:04Z'),
  ])
})

it('监控时间兼容裸时间与历史监视格式', () => {
  expect(jobMonitorRange('2026-05-03 23:20:03', '05-04-2026, 00:30:00')).toEqual([
    Date.parse('2026-05-03T23:20:02+08:00'),
    Date.parse('2026-05-04T00:30:01+08:00'),
  ])
})

it('监控时间缺失、非法或反向时返回 null', () => {
  expect(jobMonitorRange(null, '2026-05-04T00:30:00Z')).toBeNull()
  expect(jobMonitorRange('2026-05-03T23:20:03Z', undefined)).toBeNull()
  expect(jobMonitorRange('', '')).toBeNull()
  expect(jobMonitorRange('not-a-time', '2026-05-04T00:30:00Z')).toBeNull()
  expect(jobMonitorRange('2026-05-04T00:30:00Z', '2026-05-03T23:20:03Z')).toBeNull()
})

it('编辑后停止轮询，手动区间不变，恢复后回到最近一小时', async () => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-09-14T12:00:00Z'))
  vi.stubGlobal('document', { hidden: false })
  const scope = effectScope()
  const refresh = vi.fn(async () => {})
  const cancel = vi.fn()
  const time = scope.run(() => useDetailTime(refresh, cancel))
  if (!time) throw new Error('Inactive scope')
  time.initialize(Date.parse('2026-09-12T00:00:00Z'))
  time.startPolling()
  await vi.advanceTimersByTimeAsync(10000)
  expect(refresh).toHaveBeenCalledTimes(1)
  time.pause()
  expect(time.automatic.value).toBe(false)
  expect(cancel).toHaveBeenCalledTimes(1)
  await time.select(['2026-09-13T10:00:00Z', '2026-09-13T11:00:00Z'])
  const frozen = [...time.range.value]
  await vi.advanceTimersByTimeAsync(30000)
  expect(refresh).toHaveBeenCalledTimes(2)
  expect(time.range.value).toEqual(frozen)
  await time.resume()
  expect(time.automatic.value).toBe(true)
  expect(time.range.value[1] - time.range.value[0]).toBe(3600000)
  expect(time.range.value[1]).toBe(Date.now())
  scope.stop()
  await vi.advanceTimersByTimeAsync(30000)
  expect(refresh).toHaveBeenCalledTimes(3)
})

it('检测到 STOP 后自动切换到监控首末固定窗口', async () => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-09-14T12:00:00Z'))
  vi.stubGlobal('document', { hidden: false })
  const scope = effectScope()
  const status = ref('RUNNING')
  const time = scope.run(() => useDetailTime(vi.fn(async () => {}), vi.fn(), () => status.value))
  if (!time) throw new Error('Inactive scope')
  try {
    const from = Date.parse('2026-09-13T10:00:00Z')
    const to = Date.parse('2026-09-13T11:00:00Z')
    time.setMonitorSpan([from, to])
    status.value = 'STOP'
    await nextTick()
    expect(time.applyAutoSpan()).toBe(true)
    expect(time.range.value).toEqual([from, to])
  } finally { scope.stop() }
})

it('STOP 自适应不覆盖用户手动选择的窗口', async () => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-09-14T12:00:00Z'))
  vi.stubGlobal('document', { hidden: false })
  const scope = effectScope()
  const time = scope.run(() => useDetailTime(vi.fn(async () => {}), vi.fn()))
  if (!time) throw new Error('Inactive scope')
  try {
    await time.select(['2026-09-13T09:00:00Z', '2026-09-13T09:30:00Z'])
    const frozen = [...time.range.value]
    time.setMonitorSpan([Date.parse('2026-09-13T10:00:00Z'), Date.parse('2026-09-13T11:00:00Z')])
    expect(time.applyAutoSpan()).toBe(false)
    expect(time.range.value).toEqual(frozen)
  } finally { scope.stop() }
})

it('全范围窗口左界固定，RUNNING 右界随轮询推进且恢复后保持', async () => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-09-14T12:00:00Z'))
  vi.stubGlobal('document', { hidden: false })
  const scope = effectScope()
  const time = scope.run(() => useDetailTime(vi.fn(async () => {}), vi.fn()))
  if (!time) throw new Error('Inactive scope')
  try {
    const from = Date.parse('2026-09-13T10:00:00Z')
    time.setMonitorSpan([from, from + 3_600_000])
    expect(time.armFullRange()).toBe(true)
    expect(time.range.value[0]).toBe(from)
    expect(time.range.value[1]).toBe(Date.now())
    time.startPolling()
    await vi.advanceTimersByTimeAsync(10000)
    expect(time.range.value[0]).toBe(from)
    expect(time.range.value[1]).toBe(Date.now())
    time.pause()
    await time.resume()
    expect(time.range.value[0]).toBe(from)
    expect(time.range.value[1]).toBe(Date.now())
  } finally { scope.stop() }
})

it('缺少监控时间时全范围不可用', () => {
  const scope = effectScope()
  const time = scope.run(() => useDetailTime(vi.fn(async () => {}), vi.fn()))
  if (!time) throw new Error('Inactive scope')
  try {
    expect(time.armFullRange()).toBe(false)
    expect(time.applyAutoSpan()).toBe(false)
  } finally { scope.stop() }
})
