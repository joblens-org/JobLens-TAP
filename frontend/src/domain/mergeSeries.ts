/**
 * 时序数据增量合并（无 Vue 依赖，可单测）。
 * since 增量模式下按标准化时间戳去重合并两个数据系列，
 * incoming 覆盖 existing 相同时间戳数据，并按时间窗口过滤。
 */
import { normalizeTs } from './datetime'

/** 图表数据段结构 */
export interface ChartDataSection {
  timestamp: string[]
  value: number[] | Record<string, number[]>
  hostname?: string[]
  jobinfo?: string[]
  [key: string]: unknown
}

/**
 * since 增量模式下按时间戳合并两个数据系列
 * 以 normalized 时间戳去重，incoming 覆盖 existing 相同时间戳数据
 */
export function mergeTimestampsSeries(
  existing: ChartDataSection | undefined,
  incoming: ChartDataSection | undefined,
  winStart: string | null,
  winEnd: string | null
): ChartDataSection {
  if (!incoming || !incoming.timestamp) return existing || ({} as ChartDataSection)
  if (incoming.timestamp.length === 0) return existing || incoming || ({} as ChartDataSection)
  if (!existing || !existing.timestamp || existing.timestamp.length === 0) return incoming

  // 以标准化时间戳建映射
  const map: Record<string, { src: ChartDataSection; idx: number }> = {}
  let i: number, norm: string

  for (i = 0; i < existing.timestamp.length; i++) {
    norm = normalizeTs(existing.timestamp[i])
    map[norm] = { src: existing, idx: i }
  }
  for (i = 0; i < incoming.timestamp.length; i++) {
    norm = normalizeTs(incoming.timestamp[i])
    map[norm] = { src: incoming, idx: i }
  }

  const sortedKeys = Object.keys(map).sort()

  // 检测 value 是嵌套对象还是扁平数组
  const isNestedValue =
    existing.value &&
    typeof existing.value === 'object' &&
    !Array.isArray(existing.value)

  // 构建结果
  const result: any = { timestamp: [] }
  let vKeys: string[] = []

  if (isNestedValue) {
    result.value = {}
    const existingVal = (existing.value || {}) as Record<string, unknown>
    const incomingVal = (incoming.value || {}) as Record<string, unknown>

    // 找出时序键
    const preserveValueKeys: string[] = []
    for (const vkName in { ...existingVal, ...incomingVal }) {
      const incomingArr = incomingVal[vkName]
      const existingArr = existingVal[vkName]
      if (
        (Array.isArray(incomingArr) && incomingArr.length === incoming.timestamp.length) ||
        (Array.isArray(existingArr) && existingArr.length === existing.timestamp.length)
      ) {
        vKeys.push(vkName)
      } else {
        preserveValueKeys.push(vkName)
      }
    }
    for (const vk of vKeys) {
      result.value[vk] = []
    }
    for (const preserveKey of preserveValueKeys) {
      if (hasPreservedPayload(incomingVal[preserveKey])) {
        result.value[preserveKey] = incomingVal[preserveKey]
      } else if (hasPreservedPayload(existingVal[preserveKey])) {
        result.value[preserveKey] = existingVal[preserveKey]
      } else if (incomingVal[preserveKey] !== undefined) {
        result.value[preserveKey] = incomingVal[preserveKey]
      } else {
        result.value[preserveKey] = existingVal[preserveKey]
      }
    }
  } else {
    result.value = []
  }

  // 复制额外数组字段（hostname、jobinfo 等）
  const extraKeys: string[] = []
  for (const ek in existing) {
    const existingRecord = existing as unknown as Record<string, unknown>
    if (
      existing.hasOwnProperty(ek) &&
      ek !== 'timestamp' &&
      ek !== 'value' &&
      Array.isArray(existingRecord[ek])
    ) {
      extraKeys.push(ek)
      result[ek] = []
    }
  }

  // 遍历排序后的键，过滤时间窗口
  for (i = 0; i < sortedKeys.length; i++) {
    norm = sortedKeys[i]
    if (winStart && norm < winStart) continue
    if (winEnd && norm > winEnd) continue

    const entry = map[norm]
    const src = entry.src
    const idx = entry.idx

    result.timestamp.push(norm)

    if (isNestedValue) {
      for (const vk of vKeys) {
        const srcVal = (src.value as Record<string, number[]>)[vk]
        result.value[vk].push(srcVal != null ? srcVal[idx] : null)
      }
    } else {
      result.value.push(src.value != null ? (src.value as number[])[idx] : null)
    }

    for (const ek of extraKeys) {
      const srcRecord = src as unknown as Record<string, unknown>
      const field = srcRecord[ek]
      const val = Array.isArray(field) ? field[idx] : null
      result[ek].push(val != null ? val : '')
    }
  }

  if (result.timestamp.length === 0 && existing.timestamp && existing.timestamp.length > 0) {
    return existing
  }

  return result
}

/** 判断非时序附加字段是否包含可用负载，避免增量空对象覆盖全量 fileIO/paths */
export function hasPreservedPayload(value: unknown): boolean {
  if (Array.isArray(value)) {
    if (value.length === 0) return false
    return value.some(item => (Array.isArray(item) ? item.length > 0 : item != null))
  }
  if (value && typeof value === 'object') {
    return Object.keys(value).length > 0
  }
  return value != null
}
