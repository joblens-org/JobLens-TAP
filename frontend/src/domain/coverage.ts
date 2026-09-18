/**
 * 区间覆盖存储（详情管线 v2）。
 *
 * 浏览器拥有"哪些时间范围已被完整查询"的状态，并据此计算还需要查询什么：
 * - 区间代数：normalize / merge / subtract / intersect / contains / isEqual；
 * - 缺口计算：missingIntervals；
 * - 补查规划：planQuery（缺失缺口 ∪ 回查跨度 − 在途集合）；
 * - 提交语义：commitInterval（成功→推进覆盖；失败/取消/截断→覆盖不动）；
 * - 淘汰联动：evict（数据窗口收缩时同步收缩覆盖）。
 *
 * 约定：
 * - 所有区间为半开区间 [start, end)，epoch 毫秒；
 * - 所有函数为纯函数：不修改入参，输出一律归一化（排序、合并、丢弃零长度/倒置/非有限区间）；
 * - 本模块不做网络、不含 Vue 响应式，供 useDetailStream（todo #11）消费。
 */

/** 半开区间 [start, end)，epoch 毫秒。 */
export interface Interval {
  start: number
  end: number
}

/** raw 模式（以及一切桶宽的）回查跨度下限：60 秒。 */
export const RAW_REQUERY_MS = 60_000

/** 区间是否有效：有限且严格为正长度（倒置/零长度视为空集）。 */
function isValidInterval(iv: Interval): boolean {
  return Number.isFinite(iv.start) && Number.isFinite(iv.end) && iv.end > iv.start
}

/**
 * 归一化：过滤无效区间（零长度/倒置/NaN），按起点排序后合并重叠与相邻段。
 * 幂等：normalize(normalize(x)) 与 normalize(x) 深度相等。
 */
export function normalize(intervals: readonly Interval[]): Interval[] {
  const sorted = intervals
    .filter(isValidInterval)
    .map(iv => ({ start: iv.start, end: iv.end }))
    .sort((a, b) => a.start - b.start || a.end - b.end)
  const out: Interval[] = []
  for (const iv of sorted) {
    const last = out[out.length - 1]
    if (last && iv.start <= last.end) last.end = Math.max(last.end, iv.end)
    else out.push(iv)
  }
  return out
}

/** 合并区间集合（normalize 的别名，读起来更贴近"并集"语义）。 */
export function merge(intervals: readonly Interval[]): Interval[] {
  return normalize(intervals)
}

/** 集合差 a − b：从 a 中挖去与 b 重叠的部分，结果保持归一化。 */
export function subtract(a: readonly Interval[], b: readonly Interval[]): Interval[] {
  const holes = normalize(b)
  const out: Interval[] = []
  for (const iv of normalize(a)) {
    let cursor = iv.start
    for (const hole of holes) {
      if (hole.end <= cursor) continue
      if (hole.start >= iv.end) break
      if (hole.start > cursor) out.push({ start: cursor, end: hole.start })
      cursor = Math.max(cursor, hole.end)
    }
    if (cursor < iv.end) out.push({ start: cursor, end: iv.end })
  }
  return out
}

/** 集合交 a ∩ b：两两求交，结果保持归一化。 */
export function intersect(a: readonly Interval[], b: readonly Interval[]): Interval[] {
  const out: Interval[] = []
  for (const x of normalize(a)) {
    for (const y of normalize(b)) {
      const start = Math.max(x.start, y.start)
      const end = Math.min(x.end, y.end)
      if (end > start) out.push({ start, end })
    }
  }
  return normalize(out)
}

/** 时刻 t 是否落在集合内（半开语义：start ≤ t < end）。 */
export function contains(intervals: readonly Interval[], t: number): boolean {
  return normalize(intervals).some(iv => iv.start <= t && t < iv.end)
}

/** 两个集合在归一化后是否深度相等。 */
export function isEqual(a: readonly Interval[], b: readonly Interval[]): boolean {
  const x = normalize(a)
  const y = normalize(b)
  return x.length === y.length && x.every((iv, i) => iv.start === y[i].start && iv.end === y[i].end)
}

/** 窗口内尚未覆盖的缺口集合：window − covered。 */
export function missingIntervals(window: Interval, covered: readonly Interval[]): Interval[] {
  return subtract([window], covered)
}

/**
 * 回查跨度长度（毫秒）：
 * - raw 模式（bucketWidthMs === null）固定 60 秒；
 * - 分桶模式取 max(60 秒, 2 × 桶宽)，保证尾桶（可能 incomplete）与相邻桶被完整重查；
 * - 非正桶宽视为畸形输入，按 raw 下限兜底。
 * 参数 now 仅为签名对齐保留（跨度与当前时刻无关）。
 */
export function requeryFloor(_now: number, bucketWidthMs: number | null): number {
  if (bucketWidthMs === null || bucketWidthMs <= 0) return RAW_REQUERY_MS
  return Math.max(RAW_REQUERY_MS, 2 * bucketWidthMs)
}

/**
 * 补查规划：现在应当发起查询的区间集合。
 *
 * 输出 = 归一化(missingIntervals(window, covered) ∪ 回查跨度) − inflight。
 * - 回查跨度为 [now − requeryFloor, now)，分桶模式下起点向下对齐到桶边界
 *   （floor(ts / bucketWidthMs) × bucketWidthMs），保证与后端 epoch 对齐桶一致；
 * - inflight 为当前在途查询已认领的区间，扣除以避免重复请求；
 * - 尾桶不变式：扣除 inflight 之前的"查询意图集"必须覆盖后端上次返回的
 *   covered_until 到 now 的每一毫秒（回查范围 ⊇ [covered_until, to]）。
 */
export function planQuery(
  window: Interval,
  covered: readonly Interval[],
  inflight: readonly Interval[],
  bucketWidthMs: number | null,
  now: number,
): Interval[] {
  const span = requeryFloor(now, bucketWidthMs)
  let requeryStart = now - span
  if (bucketWidthMs !== null && bucketWidthMs > 0) {
    requeryStart = Math.floor(requeryStart / bucketWidthMs) * bucketWidthMs
  }
  const wanted = merge([...missingIntervals(window, covered), { start: requeryStart, end: now }])
  return subtract(wanted, inflight)
}

/**
 * 提交语义：一次查询结束时如何推进覆盖。
 * - ok === true：把该区间并入覆盖（合并去重）。即使响应为空也记为已完整查询——
 *   这正是 v2"空成功响应清除该区间旧数据"的实现基础（数据层据此清旧，覆盖层标记已查）；
 * - ok === false（失败/取消/截断）：覆盖保持不变，返回内容相等的新数组。
 */
export function commitInterval(covered: readonly Interval[], interval: Interval, ok: boolean): Interval[] {
  if (!ok) return normalize(covered)
  return merge([...covered, interval])
}

/** 淘汰联动：把覆盖收缩到保留窗口内，与数据淘汰保持同步（不留下已逐出数据上的陈旧覆盖）。 */
export function evict(covered: readonly Interval[], keepWindow: Interval): Interval[] {
  return intersect(covered, [keepWindow])
}
