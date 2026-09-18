import { afterEach, expect, it, vi } from 'vitest'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function stubFrameQueue(): Array<() => void> {
  const frames: Array<() => void> = []
  vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
    frames.push(() => callback(0))
    return frames.length
  })
  return frames
}

it('同一批任务在帧预算内一并执行，rAF 前夕不入队执行', async () => {
  vi.resetModules()
  const frames = stubFrameQueue()
  vi.spyOn(performance, 'now').mockReturnValue(0)
  const { scheduleRender } = await import('../renderScheduler')
  const ran: number[] = []
  scheduleRender(() => ran.push(1))
  scheduleRender(() => ran.push(2))
  expect(ran).toEqual([])
  expect(frames).toHaveLength(1)
  frames.shift()?.()
  expect(ran).toEqual([1, 2])
})

it('单帧超出时间预算时余下任务延后一帧', async () => {
  vi.resetModules()
  const frames = stubFrameQueue()
  let clock = 0
  vi.spyOn(performance, 'now').mockImplementation(() => clock)
  const { scheduleRender } = await import('../renderScheduler')
  const ran: string[] = []
  scheduleRender(() => { ran.push('slow'); clock = 100 })
  scheduleRender(() => ran.push('next'))
  frames.shift()?.()
  expect(ran).toEqual(['slow'])
  expect(frames).toHaveLength(1)
  frames.shift()?.()
  expect(ran).toEqual(['slow', 'next'])
})

it('单个任务抛错不阻塞后续任务', async () => {
  vi.resetModules()
  const frames = stubFrameQueue()
  vi.spyOn(performance, 'now').mockReturnValue(0)
  vi.spyOn(console, 'error').mockImplementation(() => {})
  const { scheduleRender } = await import('../renderScheduler')
  const ran: string[] = []
  scheduleRender(() => { throw new Error('boom') })
  scheduleRender(() => ran.push('after'))
  frames.shift()?.()
  expect(ran).toEqual(['after'])
})

it('无 requestAnimationFrame 环境同步执行', async () => {
  vi.resetModules()
  vi.stubGlobal('requestAnimationFrame', undefined)
  const { scheduleRender } = await import('../renderScheduler')
  const ran: number[] = []
  scheduleRender(() => ran.push(1))
  expect(ran).toEqual([1])
})
