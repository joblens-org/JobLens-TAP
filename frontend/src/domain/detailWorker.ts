import { DetailStreamError, sectionResolution, type Json, type SectionPatch } from './detailStream'
import { applyEntityPatch, emptyOutput, entityKey, hasTimestamp, type DetailOutput, type EntitySeries } from './detailEntities'
import { mergeDetailFragments, type DetailWindow } from './detailMerge'

type Size = { readonly bytes: number; readonly cells: number }
const sizes = new WeakMap<object, Size>()
function retained(value: Json | DetailOutput | Readonly<Record<string, DetailOutput>>): Size {
  if (value === null) return { bytes: 8, cells: 1 }
  if (typeof value === 'string') return { bytes: JSON.stringify(value).length * 2, cells: 1 }
  if (typeof value !== 'object') return { bytes: JSON.stringify(value).length * 2, cells: 1 }
  const cached = sizes.get(value)
  if (cached) return cached
  let bytes = 4
  let cells = 1
  for (const [key, child] of Object.entries(value)) {
    if (child === undefined) continue
    const size = retained(child)
    bytes += size.bytes + 2 + (Array.isArray(value) ? 0 : JSON.stringify(key).length * 2 + 2)
    cells += size.cells
    if (cells > 2000000) throw new DetailStreamError('state_budget')
    if (bytes > 32 * 1024 * 1024) throw new DetailStreamError('cache_budget', 'Detail exceeds 32 MiB; narrow the time range')
  }
  const size = { bytes, cells }
  sizes.set(value, size)
  return size
}

// 保留调用契约；本地协作执行，不再跨 Worker 克隆。prior 是本轮 staging 增量
// （todo #11 起调用方不再复制 committed 全量传入），返回值为可直接并回 staging 的快照。
export async function mergeInWorker(input: { readonly prior: Record<string, DetailOutput>; readonly patches: SectionPatch[]; readonly window: DetailWindow }, signal: AbortSignal): Promise<Record<string, DetailOutput>> {
  signal.throwIfAborted()
  const updates = { ...input.prior }
  const groups = new Map<string, SectionPatch[]>()
  for (let index = 0; index < input.patches.length; index++) {
    if (index % 128 === 0) {
      await new Promise<void>(resolve => setTimeout(resolve, 0))
      signal.throwIfAborted()
    }
    const patch = input.patches[index]
    if (!patch) continue
    const key = entityKey(patch)
    const group = groups.get(key) ?? []
    group.push(patch)
    groups.set(key, group)
  }
  for (const group of groups.values()) {
    let pending: SectionPatch[] = []
    const flush = () => {
      const first = pending[0]
      if (!first) return
      const output = updates[first.output] ?? emptyOutput()
      const prior = output.entities[entityKey(first)]?.payload ?? {}
      const payload = mergeDetailFragments(prior, pending.map(patch => patch.payload), input.window)
      if (!hasTimestamp(payload)) throw new DetailStreamError('invalid_timestamp')
      const previous = output.entities[entityKey(first)]
      const entities = { ...output.entities, [entityKey(first)]: { key: entityKey(first), entity: first.entity, aggregation: first.aggregation, payload, ...(previous?.resolution ? { resolution: previous.resolution } : {}) } }
      if (Object.keys(entities).length > 256) throw new DetailStreamError('entity_budget')
      updates[first.output] = { ...output, entities, complete: false }
      pending = []
    }
    for (const patch of group) {
      if (patch.mode === 'replace' || patch.statistics_only || sectionResolution(patch)) {
        flush()
        updates[patch.output] = applyEntityPatch(updates[patch.output] ?? emptyOutput(), patch, input.window)
      } else pending.push(patch)
    }
    flush()
    await new Promise<void>(resolve => setTimeout(resolve, 0))
    signal.throwIfAborted()
  }
  for (const [name, output] of Object.entries(updates)) {
    const entities: Record<string, EntitySeries> = {}
    let changed = false
    for (const [key, entry] of Object.entries(output.entities)) {
      const payload = mergeDetailFragments(entry.payload, [], input.window)
      if (!hasTimestamp(payload)) throw new DetailStreamError('invalid_timestamp')
      entities[key] = payload === entry.payload ? entry : { ...entry, payload }
      changed ||= payload !== entry.payload
    }
    if (changed) updates[name] = { ...output, entities }
    await new Promise<void>(resolve => setTimeout(resolve, 0))
    signal.throwIfAborted()
  }
  retained(updates)
  signal.throwIfAborted()
  return updates
}
