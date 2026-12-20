export const MAX_PROJECTION_CELLS = 500000
export function projectionAllowed(entities: number, timestamps: number): boolean {
  return entities <= MAX_PROJECTION_CELLS / Math.max(1, timestamps)
}
export function scaleNullable(values: readonly (number | null)[], options: { readonly power: number; readonly negative: boolean }): (number | null)[] {
  const divisor = 1024 ** options.power
  return values.map(value => value === null ? null : value / divisor * (options.negative ? -1 : 1))
}
