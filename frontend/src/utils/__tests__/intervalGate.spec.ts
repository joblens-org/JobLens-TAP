import { expect, it } from 'vitest'
import { createIntervalGate } from '../intervalGate'

it('首轮立即放行，间隔内关闭，到期后再次放行', () => {
  let now = 1000
  const gate = createIntervalGate(1000, () => now)
  expect(gate.due()).toBe(true)
  expect(gate.due()).toBe(false)
  now = 1999
  expect(gate.due()).toBe(false)
  now = 2000
  expect(gate.due()).toBe(true)
  expect(gate.due()).toBe(false)
})

it('放行时以调用时刻起算新的间隔', () => {
  let now = 0
  const gate = createIntervalGate(30_000, () => now)
  expect(gate.due()).toBe(true)
  now = 40_000
  expect(gate.due()).toBe(true)
  now = 69_999
  expect(gate.due()).toBe(false)
  now = 70_000
  expect(gate.due()).toBe(true)
})
