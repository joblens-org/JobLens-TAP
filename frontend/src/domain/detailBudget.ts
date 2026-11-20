/**
 * detailBudget — 详情载荷的点预算裁剪（图表级，按图表 target_points）。
 *
 * raw 表示的载荷时间轴不是"有观测的时间戳"，而是本轮请求窗口内 `target_points/2`
 * 个等分桶起点（后端 emitRaw / 稀疏树的整网格）。每次 10 s 增量刷新都会带来一批
 * 与已提交轴不重合的时间戳，若原样并集，轴会随刷新单调增长（每轮 +target/2），
 * 很快触达 detailMerge 的 10001 点硬上限并让该图永久失败（只能整页刷新恢复）。
 *
 * 这里按图表预算收敛：
 * - 所有实体轴并集未超预算 → 原样返回（保留空桶位置，band/热力图缺口不受影响）；
 * - 超预算 → 只保留"有观测"的时间戳（跨实体取并集：同一 output 的 min/max/raw
 *   实体必须落在同一组时间戳上，否则 EntityPanel 的 zip 与面板的按索引对齐会错位）；
 * - 观测数仍超预算 → 在观测点上等距抽稀（首尾保留，覆盖整个窗口）；
 * - 某个实体自身没有任何观测 → 保留原样，避免只有标量/静态字段的实体被清空。
 *
 * 纯函数、无 Vue 依赖；由 useDetailStream 在提交轮（mergeCommitted / 整窗重建）
 * 调用，是"提交进 chartData 的载荷"的最后一道收敛。
 */
import type { DetailOutput, EntitySeries } from './detailEntities'
import { hasTimestamp } from './detailEntities'
import type { Json, JsonObject } from './detailStream'
import { isJsonObject } from './detailMerge'
import { filterPayload } from './detailSplice'

type AxisPayload = JsonObject & { timestamp: string[] }

/** 该点是否有观测：null 为无；band 对象任一非 null 边界即算有。 */
function hasSignal(value: Json): boolean {
  if (value === null) return false
  if (Array.isArray(value)) return true
  if (isJsonObject(value)) {
    const low = value.min
    const high = value.max
    if (low !== undefined || high !== undefined) {
      return (low !== undefined && low !== null) || (high !== undefined && high !== null)
    }
    return true
  }
  return true
}

/** 收集载荷时间轴上有观测的时间戳（自有轴嵌套对象按自己的轴递归）。 */
function collectObserved(payload: AxisPayload, into: Set<string>): void {
  const axis = payload.timestamp
  const walk = (value: Json): void => {
    if (Array.isArray(value)) {
      // 长度与轴不一致的数组不是轴对齐数据（paths / 设备级明细），不参与掩码。
      if (value.length !== axis.length) return
      for (let index = 0; index < axis.length; index++) {
        if (hasSignal(value[index])) into.add(axis[index])
      }
      return
    }
    if (isJsonObject(value)) {
      if (hasTimestamp(value)) {
        collectObserved(value, into)
        return
      }
      for (const child of Object.values(value)) walk(child)
    }
  }
  for (const [field, value] of Object.entries(payload)) {
    if (field === 'timestamp' || field === 'paths') continue
    walk(value)
  }
}

/** 等距抽样：首尾都保留，最多 budget 个（budget ≥ 2）。 */
function sampleEvenly(times: readonly string[], budget: number): string[] {
  if (times.length <= budget) return [...times]
  if (budget <= 1) return [times[times.length - 1]]
  const scale = (times.length - 1) / (budget - 1)
  const out: string[] = []
  for (let index = 0; index < budget; index++) out.push(times[Math.round(index * scale)])
  return out
}

export function trimOutputToBudget(output: DetailOutput, budget: number): DetailOutput {
  if (!Number.isFinite(budget) || budget < 2) return output
  const axis = new Set<string>()
  for (const entry of Object.values(output.entities)) {
    for (const time of entry.payload.timestamp) axis.add(time)
  }
  if (axis.size <= budget) return output
  const observed = new Set<string>()
  for (const entry of Object.values(output.entities)) collectObserved(entry.payload, observed)
  if (observed.size === 0) return output
  const keep = observed.size <= budget ? observed : new Set(sampleEvenly([...observed].sort(), budget))
  const entities: Record<string, EntitySeries> = {}
  let changed = false
  for (const [key, entry] of Object.entries(output.entities)) {
    // 统一按跨实体的 keep 集裁剪：同组 min/max/raw 实体必须落在同一组时间戳上，
    // 否则 EntityPanel 的 zip 与面板按索引对齐会错位；无观测的实体因此被清空，
    // 由 EntityPanel 的 timestamp.length 过滤掉（不参与渲染）。
    const payload = filterPayload(entry.payload, time => keep.has(time))
    if (payload === entry.payload) {
      entities[key] = entry
      continue
    }
    entities[key] = { ...entry, payload }
    changed = true
  }
  return changed ? { ...output, entities } : output
}
