import { mergeDetailPayload, type DetailWindow } from './detailMerge'
import { DetailStreamError, sectionResolution, type JsonObject, type SectionPatch } from './detailStream'

export type EntitySeries = {
  readonly key: string
  readonly entity: SectionPatch['entity']
  readonly aggregation: SectionPatch['aggregation']
  readonly payload: JsonObject & { timestamp: string[] }
  readonly resolution?: JsonObject
}
export type DetailOutput = {
  readonly entities: Readonly<Record<string, EntitySeries>>
  readonly statistics: Readonly<Record<string, JsonObject>>
  readonly complete: boolean
}
export function emptyOutput(): DetailOutput { return { entities: {}, statistics: {}, complete: false } }
export function pointBudget(width: number): number { return Math.max(2, Math.min(10000, Math.floor(width))) }
export function entityKey(patch: SectionPatch): string {
  return JSON.stringify([patch.output, patch.entity.collector, patch.entity.cluster, patch.entity.host, patch.aggregation])
}
export function hasTimestamp(payload: JsonObject): payload is JsonObject & { timestamp: string[] } {
  return Array.isArray(payload.timestamp) && payload.timestamp.every(time => typeof time === 'string')
}
export function applyEntityPatch(output: DetailOutput, patch: SectionPatch, window: DetailWindow): DetailOutput {
  if (patch.statistics_only) {
    const key = JSON.stringify([patch.output, patch.entity.cluster])
    return { ...output, complete: false, statistics: { ...output.statistics, [key]: { ...patch.payload, cluster: patch.entity.cluster, output: patch.output } } }
  }
  const key = entityKey(patch)
  const previous = output.entities[key]
  const merged = mergeDetailPayload(patch.mode === 'replace' ? {} : previous?.payload ?? {}, patch.payload, window)
  if (!hasTimestamp(merged)) throw new DetailStreamError('invalid_timestamp')
  const resolution = sectionResolution(patch) ?? previous?.resolution
  const entities = { ...output.entities, [key]: { key, entity: patch.entity, aggregation: patch.aggregation, payload: merged, ...(resolution ? { resolution } : {}) } }
  if (Object.keys(entities).length > 256) throw new DetailStreamError('entity_budget', 'Too many entities; narrow the query')
  return { ...output, entities, complete: false }
}
