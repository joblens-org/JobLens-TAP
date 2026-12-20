/**
 * 详情载荷的区间裁剪与结构相等（详情管线 v2，todo #11）。
 *
 * 轴对齐模型与 detailMerge.mergeDetailFragments 严格一致：
 * - 带自有 timestamp 轴的对象按自身轴对齐；无轴对象内的数组字段对齐到
 *   最近带轴祖先的轴（merge 的数组分支按 `source.times` 下标映射）；
 * - `paths` 是集合语义字段（merge 中走 set-union 特殊分支），不按轴掩蔽；
 * - 标量字段非轴对齐，原样保留（其新旧取舍由 merge 的 newest-wins 决定）。
 *
 * 两个纯函数均为 no-op 安全：无任何点被丢弃时返回原引用，
 * 供"无变化刷新不触发重渲染"的深层相等短路使用。
 */
import type { Interval } from './coverage'
import { hasTimestamp } from './detailEntities'
import { isJsonObject } from './detailMerge'
import type { Json, JsonObject } from './detailStream'

/** 带时间轴的载荷（EntitySeries.payload 的形状）。 */
export type AxisPayload = JsonObject & { timestamp: string[] }

/**
 * 按谓词过滤载荷的每条时间轴：轴点被丢弃时，对齐于该轴的数组字段
 * 同步按下标过滤；无轴嵌套对象沿最近带轴祖先的轴递归。
 * 全部保留时返回原引用（零拷贝 no-op）。
 */
export function filterPayload(payload: AxisPayload, keep: (ts: string) => boolean): AxisPayload {
  const mask = payload.timestamp.map(keep)
  if (mask.every(Boolean)) return payload
  return splicePayloadByMask(payload, mask, keep)
}

function splicePayloadByMask(payload: AxisPayload, mask: readonly boolean[], keep: (ts: string) => boolean): AxisPayload {
  // walk 只会进入"无自有轴"的对象——其数组字段对齐到本闭包的 payload 轴。
  const walk = (value: Json): Json => {
    if (Array.isArray(value)) {
      return value.length === payload.timestamp.length ? value.filter((_, index) => mask[index] === true) : value
    }
    if (isJsonObject(value)) {
      if (hasTimestamp(value)) return filterPayload(value, keep)
      const out: JsonObject = {}
      for (const [field, child] of Object.entries(value)) out[field] = walk(child)
      return out
    }
    return value
  }
  const result: AxisPayload = { timestamp: payload.timestamp.filter((_, index) => mask[index] === true) }
  for (const [field, value] of Object.entries(payload)) {
    if (field === 'timestamp') continue
    result[field] = field === 'paths' ? value : walk(value)
  }
  return result
}

/**
 * 保留时间窗 [keep.start, keep.end] 内的轴点（闭区间，与 retain 的调用语义一致）。
 *
 * 与 filterPayload(payload, 同谓词) 等价，但利用载荷时间轴升序的前提（merge 的
 * prune 已排序去重）先做首尾快检、再用二分定位边界，把窗口只平移少量点的高频
 * 刷新从 O(点数) 的逐点 Date.parse 降为 O(log 点数)。
 */
export function cropPayloadToWindow(payload: AxisPayload, keep: Interval): AxisPayload {
  const times = payload.timestamp
  const length = times.length
  if (length === 0) return payload
  if (Date.parse(times[0]) >= keep.start && Date.parse(times[length - 1]) <= keep.end) return payload
  const startIndex = lowerBoundTime(times, keep.start)
  const endIndex = upperBoundTime(times, keep.end)
  if (startIndex === 0 && endIndex === length) return payload
  const mask = new Array<boolean>(length).fill(false)
  for (let index = startIndex; index < endIndex; index++) mask[index] = true
  return splicePayloadByMask(payload, mask, ts => {
    const ms = Date.parse(ts)
    return ms >= keep.start && ms <= keep.end
  })
}

/** 首个 epoch ≥ target 的下标（times 升序）。 */
function lowerBoundTime(times: readonly string[], target: number): number {
  let low = 0
  let high = times.length
  while (low < high) {
    const mid = (low + high) >> 1
    if (Date.parse(times[mid]) < target) low = mid + 1
    else high = mid
  }
  return low
}

/** 首个 epoch > target 的下标（times 升序），即保留区间的右开边界。 */
function upperBoundTime(times: readonly string[], target: number): number {
  let low = 0
  let high = times.length
  while (low < high) {
    const mid = (low + high) >> 1
    if (Date.parse(times[mid]) <= target) low = mid + 1
    else high = mid
  }
  return low
}

/**
 * 挖除载荷中落在给定区间集合内的轴点（半开 [start, end)，epoch 毫秒）。
 * 用于原子提交：刷新轮先把 committed 在被替换区间内的旧点挖除，
 * 再与 staging 并集，得到"区间内全新、区间外保留"的结果。
 */
export function spliceOutsidePayload(payload: AxisPayload, intervals: readonly Interval[]): AxisPayload {
  if (!intervals.length) return payload
  return filterPayload(payload, ts => {
    const ms = Date.parse(ts)
    return !intervals.some(iv => iv.start <= ms && ms < iv.end)
  })
}

/** unknown 上的对象判定（先于 Array.isArray 判定，避免 unknown 被收窄成 any[]）。 */
function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

/** 键序不敏感的结构化深度相等（载荷均为 JSON 值；供 no-op 刷新判重）。 */
export function jsonEquals(a: unknown, b: unknown): boolean {
  if (a === b) return true
  if (isRecord(a) || isRecord(b)) {
    if (!isRecord(a) || !isRecord(b)) return false
    const fields = Object.keys(a)
    return fields.length === Object.keys(b).length && fields.every(field => field in b && jsonEquals(a[field], b[field]))
  }
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((item, index) => jsonEquals(item, b[index]))
  }
  return false
}
