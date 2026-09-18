import { DetailStreamError, type Json, type JsonObject } from './detailStream'

export type DetailWindow = { readonly start: number; readonly end: number }
type Source = { readonly value: Json; readonly times: readonly string[]; readonly newest: string }
const windows = new WeakMap<JsonObject, DetailWindow>()
const normalized = new WeakMap<Json[], string[]>()
const scalarEpochs = new WeakMap<JsonObject, ReadonlyMap<string, string>>()
const objectEpochs = new WeakMap<JsonObject, string>()

export function isJsonObject(value: Json | undefined): value is JsonObject {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}
function stamps(value: Json | undefined): string[] | undefined {
  if (!Array.isArray(value) || !value.every(v => typeof v === 'string')) return undefined
  const cached = normalized.get(value)
  if (cached) return cached
  const result = value.map(v => {
    const epoch = Date.parse(v)
    if (!Number.isFinite(epoch)) throw new DetailStreamError('invalid_timestamp')
    return new Date(epoch).toISOString()
  })
  normalized.set(value, result)
  normalized.set(result, result)
  return result
}
function prune(times: readonly string[], window: DetailWindow): string[] {
  const sorted = [...new Set(times)].sort()
  const first = sorted.findIndex(t => Date.parse(t) >= window.start)
  const result = sorted.slice(first < 0 ? Math.max(0, sorted.length - 1) : Math.max(0, first - 1)).filter(t => Date.parse(t) <= window.end)
  if (result.length > 10001) throw new DetailStreamError('point_budget', 'Too many points; choose a narrower time range')
  return result
}

export function mergeDetailPayload(existing: JsonObject, incoming: JsonObject, window: DetailWindow): JsonObject {
  return mergeDetailFragments(existing, [incoming], window)
}

// 按字段分派整批碎片，每个 PID 字典只创建一次，避免逐帧复制全部兄弟节点。
export function mergeDetailFragments(existing: JsonObject, incoming: readonly JsonObject[], window: DetailWindow): JsonObject {
  const single = incoming.length === 1 && Object.keys(existing).length === 0 ? incoming[0] : undefined
  const cachedWindow = single && windows.get(single)
  if (single && cachedWindow?.start === window.start && cachedWindow.end === window.end) return single
  const merge = (inputs: readonly Source[], key: string, inheritedAxis?: readonly string[]): Json => {
    const effective = inputs.map(source => {
      if (!isJsonObject(source.value)) return source
      const newest = objectEpochs.get(source.value) ?? stamps(source.value.timestamp)?.reduce((max, time) => time > max ? time : max, '') ?? source.newest
      return { ...source, newest }
    })
    let selected = effective[0]
    for (const source of effective) if (!selected || source.newest >= selected.newest) selected = source
    if (selected?.value === null) return null
    // null 是整字段删除屏障；更晚恢复对象时不能复活删除之前的字段。
    const barrier = effective.reduce((max, source) => source.value === null && source.newest > max ? source.newest : max, '')
    const sources = effective.filter(source => source.value !== null && (barrier === '' || source.newest > barrier))
    const first = sources[0]
    if (!first) return null
    if (sources.length === 1 && isJsonObject(first.value)) {
      const priorWindow = windows.get(first.value)
      if (stamps(first.value.timestamp) && priorWindow?.start === window.start && priorWindow.end === window.end) return first.value
    }
    const last = sources[sources.length - 1]
    if (key === 'paths') {
      const values = sources.flatMap(source => Array.isArray(source.value) ? source.value : [])
      return [...new Set(values)]
    }
    if (sources.some(source => isJsonObject(source.value))) {
      const fields = new Map<string, Source[]>()
      let ownAxis = false
      const allTimes: string[] = []
      for (const source of sources) {
        if (!isJsonObject(source.value)) continue
        const own = stamps(source.value.timestamp)
        ownAxis ||= own !== undefined
        const times = own ?? source.times
        const newest = times.reduce((max, time) => time > max ? time : max, '')
        const versions = scalarEpochs.get(source.value)
        if (own) allTimes.push(...own)
        for (const [field, value] of Object.entries(source.value)) {
          if (field === '__proto__' || field === 'constructor' || field === 'prototype' || field === 'timestamp') continue
          const list = fields.get(field) ?? []
          const scalar = value === null || typeof value !== 'object'
          list.push({ value, times, newest: scalar ? versions?.get(field) ?? newest : newest })
          fields.set(field, list)
        }
      }
      const axis = ownAxis ? prune(allTimes, window) : inheritedAxis
      const result: JsonObject = {}
      const versions = new Map<string, string>()
      if (ownAxis && axis) result.timestamp = [...axis]
      for (const [field, list] of fields) {
        result[field] = merge(list, field, axis)
        const value = result[field]
        if (value === null || typeof value !== 'object') {
          versions.set(field, list.reduce((max, source) => source.newest > max ? source.newest : max, ''))
        }
      }
      const old = first.value
      const epoch = sources.reduce((max, source) => source.newest > max ? source.newest : max, '')
      // 同值但版本更新仍需新节点，不能改写旧快照的 WeakMap 元数据。
      const oldVersions = isJsonObject(old) ? scalarEpochs.get(old) : undefined
      const sameVersions = oldVersions?.size === versions.size && [...versions].every(([field, version]) => oldVersions.get(field) === version)
      if (isJsonObject(old) && sameVersions && objectEpochs.get(old) === epoch && Object.keys(old).length === Object.keys(result).length && Object.entries(result).every(([field, value]) => {
        const previous = old[field]
        if (Array.isArray(value) && Array.isArray(previous) && value.length === previous.length && value.every((item, index) => item === previous[index])) { result[field] = previous; return true }
        return value === previous
      })) { windows.set(old, window); return old }
      windows.set(result, window)
      scalarEpochs.set(result, versions)
      objectEpochs.set(result, epoch)
      return result
    }
    if (sources.some(source => Array.isArray(source.value))) {
      const values = new Map<string, Json>()
      const times: string[] = []
      for (const source of sources) {
        if (!Array.isArray(source.value)) continue
        times.push(...source.times)
        const array = source.value
        source.times.forEach((time, index) => {
          if (index < array.length) values.set(time, array[index] ?? null)
        })
      }
      if (times.length === 0) return last?.value ?? null
      return (inheritedAxis ?? prune(times, window)).map(time => values.get(time) ?? null)
    }
    return selected?.value ?? null
  }
  const result = merge([existing, ...incoming].map(value => ({ value, times: [], newest: '' })), '')
  if (!isJsonObject(result)) throw new DetailStreamError('invalid_payload')
  return result
}
