import { z } from 'zod'

export type Json = null | boolean | number | string | Json[] | { [key: string]: Json }
export type JsonObject = { [key: string]: Json }
const json: z.ZodType<Json> = z.lazy(() => z.union([z.null(), z.boolean(), z.number(), z.string(), z.array(json), z.record(z.string(), json)]))
const timestamp = z.string().refine(value => Number.isFinite(Date.parse(value)))
const payload = z.record(z.string(), json).and(z.object({ timestamp: z.array(timestamp) }))

// —— meta v1 分支：形状保持原样，滚动部署兼容期不得删除/放宽 ——
const metaDataV1 = z.object({ protocol_version: z.literal(1), from: timestamp, to: timestamp }).catchall(json)
// —— meta v2 分支：additive-only，在 v1 required 键集之上额外接受五个新字段 ——
// representation/tail_incomplete 由流式管线判定、chart_id 来自图表级请求，三者可缺省；
// bucket_width_ms/target_points 当前后端总是发送（未定桶宽/未限制点数时为 null）。
const metaDataV2 = z.object({
  protocol_version: z.literal(2),
  from: timestamp,
  to: timestamp,
  representation: z.enum(['raw', 'bucket']).optional(),
  bucket_width_ms: z.number().int().positive().nullable().optional(),
  target_points: z.number().int().positive().nullable().optional(),
  tail_incomplete: z.boolean().optional(),
  chart_id: z.string().min(1).optional(),
}).catchall(json)
export type DetailMetaV1 = z.infer<typeof metaDataV1>
export type DetailMetaV2 = z.infer<typeof metaDataV2>

// —— v2 bucket（band）载荷类型：section payload 本身仍是 catch-all JSON，
// 这里只提供下游面板的类型化收窄（禁止 any / @ts-ignore）——
/** 单桶内单个指标的 min/max 摘要；桶内无样本为 null（不得建模为 0） */
export type BandMetricSummary = { min: number | null; max: number | null }
/** band 表示下 payload.value 的形状：按指标名的桶摘要 */
export type BandPayloadValue = { [metric: string]: BandMetricSummary }
/** raw 表示沿用既有形状：payload.value 为按指标与 timestamp 对齐的任意 JSON（zod 未收紧） */
export type RawPayloadValue = Json

const eventSchema = z.discriminatedUnion('type', [
  z.object({ type: z.literal('meta'), data: z.union([metaDataV1, metaDataV2]) }),
  z.object({ type: z.literal('section'), data: z.object({ output: z.string().regex(/^job_[a-zA-Z0-9_]+$/), section: z.string(), mode: z.enum(['merge', 'replace']), entity: z.object({ collector: z.string(), cluster: z.string(), host: z.string() }), aggregation: z.enum(['min', 'max', 'raw']).default('raw'), statistics_only: z.boolean().default(false), resolution: z.record(z.string(), json).optional(), payload }).catchall(json) }),
  z.object({ type: z.literal('error'), data: z.object({ kind: z.string(), message: z.string() }) }),
  z.object({ type: z.literal('done'), data: z.object({ complete: z.boolean(), truncated: z.boolean(), stop_reason: z.string(), returned: z.number().nonnegative(), covered_until: timestamp.optional(), resolution: z.record(z.string(), json).optional() }) }),
])
export type DetailEvent = z.infer<typeof eventSchema>
export type SectionPatch = Extract<DetailEvent, { type: 'section' }>['data']

/**
 * section 帧的表示声明，按优先级回退：
 * 1. 顶层 `representation`/`bucket_width_ms`——v2 后端在 section header 直接携带，
 *    是线上实际字段（`backend/services/stream_detail.py` 的 META_REPRESENTATION）；
 * 2. 内嵌 `resolution`——历史帧/测试替身形态；
 * 3. 都缺省 → undefined（徽标按 RAW 处理）。
 */
export function sectionResolution(patch: SectionPatch): JsonObject | undefined {
  const representation = patch.representation
  if (representation === 'raw' || representation === 'bucket') {
    const width = patch.bucket_width_ms
    return { representation, ...(typeof width === 'number' && Number.isFinite(width) ? { bucket_width_ms: width } : {}) }
  }
  return patch.resolution
}
export class DetailStreamError extends Error {
  constructor(readonly kind: string, message = kind) { super(message); this.name = 'DetailStreamError' }
}

export async function* readDetailStream(body: ReadableStream<Uint8Array>, limits: { readonly maxLineBytes?: number; readonly signal?: AbortSignal } = {}): AsyncGenerator<DetailEvent> {
  const reader = body.getReader()
  const decoder = new TextDecoder('utf-8', { fatal: true })
  const maxLine = limits.maxLineBytes ?? 4 * 1024 * 1024
  let buffered = ''
  let lineBytes = 0
  let totalBytes = 0
  let started = false
  let finished = false
  const cancel = () => { void reader.cancel(limits.signal?.reason) }
  limits.signal?.addEventListener('abort', cancel, { once: true })
  const parse = (line: string): DetailEvent => {
    let decoded: unknown
    try { decoded = JSON.parse(line) }
    catch (error) {
      if (error instanceof SyntaxError) throw new DetailStreamError('invalid_event', 'Malformed NDJSON event')
      throw error
    }
    const result = eventSchema.safeParse(decoded)
    if (!result.success) throw new DetailStreamError('invalid_event')
    const event = result.data
    if (finished) throw new DetailStreamError('after_done')
    if (!started && event.type !== 'meta') throw new DetailStreamError('missing_meta')
    switch (event.type) {
      case 'meta':
        if (started) throw new DetailStreamError('duplicate_meta')
        started = true
        break
      case 'error': throw new DetailStreamError(event.data.kind, event.data.message)
      case 'done': finished = true; break
      case 'section': break
      default: { const unreachable: never = event; return unreachable }
    }
    return event
  }
  try {
    while (true) {
      limits.signal?.throwIfAborted()
      const result = await reader.read()
      limits.signal?.throwIfAborted()
      if (result.done) break
      totalBytes += result.value.byteLength
      if (totalBytes > 128 * 1024 * 1024) throw new DetailStreamError('stream_budget')
      for (const byte of result.value) {
        if (byte === 10) lineBytes = 0
        else if (++lineBytes > maxLine) throw new DetailStreamError('line_budget')
      }
      buffered += decoder.decode(result.value, { stream: true })
      let newline: number
      while ((newline = buffered.indexOf('\n')) >= 0) {
        const line = buffered.slice(0, newline).trim()
        buffered = buffered.slice(newline + 1)
        if (line) yield parse(line)
      }
    }
    buffered += decoder.decode()
    if (buffered.trim()) yield parse(buffered)
    if (!finished) throw new DetailStreamError('missing_done')
  } finally {
    limits.signal?.removeEventListener('abort', cancel)
    await reader.cancel()
    reader.releaseLock()
  }
}
