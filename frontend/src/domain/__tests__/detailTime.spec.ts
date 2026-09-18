import { afterEach, expect, it, vi } from 'vitest'
import { effectScope, nextTick, ref } from 'vue'
import { liveTimeRange, normalizeSelectedRange } from '../detailTime'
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
