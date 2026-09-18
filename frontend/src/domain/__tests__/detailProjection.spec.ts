import { expect, it } from 'vitest'
import { projectionAllowed, scaleNullable } from '../detailProjection'
it('preserves null gaps when scaling and negating bytes', () => {
  expect(scaleNullable([1024, null, 0, 2048], { power: 1, negative: true })).toEqual([-1, null, -0, -2])
})
it('rejects a disjoint cartesian projection before allocating dense cells', () => {
  expect(projectionAllowed(256, 256000)).toBe(false)
  expect(projectionAllowed(4, 1000)).toBe(true)
})
