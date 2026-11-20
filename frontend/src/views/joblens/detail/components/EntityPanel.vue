<template>
  <div class="entity-panel">
    <GenericPanel :panel="panel" :data="projected" :error="error" :loading="loading" />
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import GenericPanel from './GenericPanel.vue'
import type { PanelConfig } from '@/api/joblens'
import type { DetailOutput, EntitySeries } from '@/domain/detailEntities'
import { isPairedBand, zipPairedBand } from '@/domain/representation'

const props = defineProps<{ panel: PanelConfig; output?: DetailOutput; error?: string; loading?: boolean }>()

const entries = computed(() =>
  Object.values(props.output?.entities ?? {}).filter(entry => entry.payload.timestamp.length > 0),
)

/** 同一节点（collector/cluster/host）的 min/max/raw entity 归为一组。 */
const groups = computed(() => {
  const map = new Map<string, EntitySeries[]>()
  for (const entry of entries.value) {
    const key = `${entry.entity.collector}|${entry.entity.cluster}|${entry.entity.host}`
    const list = map.get(key)
    if (list) list.push(entry)
    else map.set(key, [entry])
  }
  return [...map.values()]
})

function isObjectArray(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

/** v2 resolution（{representation, bucket_width_ms, ...}）提升到投影产物顶层，供面板与图卡徽标消费。 */
function representationProps(entry: EntitySeries): Record<string, unknown> {
  const resolution = entry.resolution
  if (!resolution) return {}
  const representation = resolution.representation
  if (representation !== 'raw' && representation !== 'bucket') return {}
  const width = resolution.bucket_width_ms
  return {
    representation,
    ...(typeof width === 'number' && Number.isFinite(width) ? { bucket_width_ms: width } : {}),
  }
}

/** payload.value 是否已是 v2 成对 band 形状（value 或某叶子为 [{min,max}|null]）。 */
function isBandPayload(value: unknown): boolean {
  return isPairedBand(value) || (isObjectArray(value) && Object.values(value).some(isPairedBand))
}

/** min/max 实体的 value 叶子表（非对象形态视为无叶子）。 */
function leafMap(value: unknown): Record<string, unknown> {
  return isObjectArray(value) ? value : {}
}

/** min/max 两条实体序列逐桶 zip 成成对 band 叶子（同桶配对，不按平行下标隐式对齐）。 */
function buildBandLeaves(minLeaves: Record<string, unknown>, maxLeaves: Record<string, unknown>): Record<string, unknown> {
  const value: Record<string, unknown> = {}
  for (const leaf of new Set([...Object.keys(minLeaves), ...Object.keys(maxLeaves)])) {
    const low = minLeaves[leaf]
    const high = maxLeaves[leaf]
    value[leaf] = Array.isArray(low) || Array.isArray(high)
      ? zipPairedBand(Array.isArray(low) ? low : [], Array.isArray(high) ? high : [])
      : { min: null, max: null }
  }
  return value
}

/**
 * 合并同一节点的 entity（保持第一分组现状，不做多节点合并/实体选择器）：
 * - v2 bucket：单一实体载荷的 value[metric] 已是同桶成对 {min,max} 字段 → 原样透传；
 * - v1 gauge：min/max 是两条独立实体序列 → 逐桶 zip 成成对字段（同桶配对，不再以
 *   平行数组下标隐式对齐）；raw 叶子（计数器/直方图/文件明细）保持原样数组。
 */
const projected = computed<Record<string, unknown>>(() => {
  const list = groups.value[0]
  if (!list?.length) return {}
  const byAgg: Record<string, EntitySeries> = {}
  for (const entry of list) byAgg[entry.aggregation] = entry
  const { min, max, raw } = byAgg
  const base = raw ?? max ?? min
  if (!base) return {}
  const rep = representationProps(base)
  const minLeaves = leafMap(min?.payload.value)
  const maxLeaves = leafMap(max?.payload.value)
  const hasBandLeaves = Object.keys(minLeaves).length > 0 || Object.keys(maxLeaves).length > 0
  const bandLeaves = hasBandLeaves ? buildBandLeaves(minLeaves, maxLeaves) : undefined
  if (!('value' in base.payload)) {
    // raw 实体是稀疏树（job_gpu 的 devices + 静态 summary、io 的 fileIO 等），
    // 同组的 min/max 实体承载 gauge 包络。把包络挂到 value 上，面板即可按 band
    // 渲染；树字段（devices 等）原样保留。
    return {
      [props.panel.metric.output]: {
        ...base.payload,
        ...(bandLeaves ? { value: bandLeaves } : {}),
        ...rep,
      },
    }
  }
  const timestamp = base.payload.timestamp
  const baseValue: unknown = base.payload.value
  let value: unknown
  if (isBandPayload(baseValue)) {
    value = baseValue
  } else if (Array.isArray(min?.payload.value) && Array.isArray(max?.payload.value)) {
    value = zipPairedBand(min.payload.value, max.payload.value)
  } else {
    value = { ...leafMap(baseValue), ...buildBandLeaves(minLeaves, maxLeaves) }
  }
  return { [props.panel.metric.output]: { timestamp, value, ...rep } }
})
</script>

<style scoped>
.entity-panel { height: 100%; min-height: 0; display: flex; flex-direction: column; gap: var(--spacing-sm); }
.entity-panel :deep(.chart-card) { flex: 1; min-height: 0; }
</style>
