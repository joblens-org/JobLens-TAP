import { describe, expect, it } from 'vitest'
import { readFile } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import { DetailStreamError, readDetailStream, type BandPayloadValue, type DetailEvent, type SectionPatch } from '../detailStream'

// 真实 v1 基线样本（12MB，只从磁盘读取，不复制进仓库）
const V1_FIXTURE = fileURLToPath(new URL('../../../tests/fixtures/detail_v1/job-9634567.0-20260916T141533Z-1.ndjson', import.meta.url))

const encoder = new TextEncoder()
const FROM = '2026-09-16T14:15:33Z'
const TO = '2026-09-16T15:15:33Z'
const metaV1 = { protocol_version: 1, from: FROM, to: TO }
const metaV2 = { protocol_version: 2, from: FROM, to: TO, representation: 'bucket', bucket_width_ms: 5000, target_points: 779, tail_incomplete: false, chart_id: 'panel-job-cpu' }
const doneFrame = { complete: true, truncated: false, stop_reason: 'exhausted', returned: 2, covered_until: TO }
const bandSection = { output: 'job_io', section: 'fileio', mode: 'merge', entity: { collector: 'new_io_usage', cluster: 'c', host: 'node-a' }, aggregation: 'min', payload: { timestamp: ['2026-09-16T14:15:35Z'], value: { read_speed: { min: 1, max: 9 }, write_speed: { min: null, max: null } } } }

const frame = (type: string, data: unknown) => encoder.encode(JSON.stringify({ type, data }) + '\n')
const raw = (text: string) => encoder.encode(text)

function streamOf(chunks: readonly Uint8Array[]): ReadableStream<Uint8Array> {
  return new ReadableStream<Uint8Array>({ start(controller) { for (const chunk of chunks) controller.enqueue(chunk); controller.close() } })
}

/** 以 256KiB 网络块的形式交付字节，模拟真实分块到达 */
function chunked(bytes: Uint8Array, size = 256 * 1024): ReadableStream<Uint8Array> {
  const views: Uint8Array[] = []
  for (let offset = 0; offset < bytes.byteLength; offset += size) views.push(bytes.subarray(offset, offset + size))
  return streamOf(views)
}

async function collect(stream: ReadableStream<Uint8Array>): Promise<DetailEvent[]> {
  const events: DetailEvent[] = []
  for await (const event of readDetailStream(stream)) events.push(event)
  return events
}

async function rejectsWith(stream: ReadableStream<Uint8Array>, kind: string): Promise<void> {
  const error = await collect(stream).then(() => { throw new Error('expected a rejection') }, (failure: unknown) => failure)
  expect(error).toBeInstanceOf(DetailStreamError)
  expect(error).toMatchObject({ kind })
}

describe('detail stream v2 protocol', () => {
  it('parses the real v1 baseline fixture from disk end to end', async () => {
    // Given：12MB 真实 v1 NDJSON，按网络块分片交付
    const bytes = await readFile(V1_FIXTURE)
    // When
    const events = await collect(chunked(bytes))
    // Then：首帧 meta(v1)、末帧 done、section 全部通过既有 v1 分支
    expect(events.at(0)).toMatchObject({ type: 'meta', data: { protocol_version: 1 } })
    expect(events.at(-1)?.type).toBe('done')
    expect(events.filter(event => event.type === 'section')).toHaveLength(events.length - 2)
    for (const event of events) {
      if (event.type === 'section') expect(event.data.output).toMatch(/^job_[a-zA-Z0-9_]+$/)
    }
  })

  it('parses a v2 response with request-derived meta fields and band payloads', async () => {
    // Given：v2 meta 携带全部五个新字段，section 载荷为 band 形状
    const stream = streamOf([frame('meta', metaV2), frame('section', bandSection), frame('done', doneFrame)])
    // When
    const events = await collect(stream)
    // Then：meta 可按 protocol_version 字面量收窄后类型安全地消费（无 any）
    const meta = events[0]
    if (meta?.type !== 'meta') throw new Error('first frame must be meta')
    if (meta.data.protocol_version !== 2) throw new Error('expected v2 meta')
    expect(meta.data).toMatchObject({ representation: 'bucket', bucket_width_ms: 5000, target_points: 779, tail_incomplete: false, chart_id: 'panel-job-cpu' })
    // And：band 载荷按导出类型收窄消费；无样本指标是 null 而不是 0
    const section = events.find((event): event is Extract<DetailEvent, { type: 'section' }> => event.type === 'section')
    if (!section) throw new Error('missing section frame')
    const patch: SectionPatch = section.data
    const band = patch.payload.value as BandPayloadValue
    expect(band.read_speed).toEqual({ min: 1, max: 9 })
    expect(band.write_speed).toEqual({ min: null, max: null })
    expect(events.at(-1)).toMatchObject({ type: 'done', data: { complete: true } })
  })

  it('parses a v2 meta that omits the stream-decided optional fields', async () => {
    // Given：当前后端只必发 bucket_width_ms/target_points（可为 null），representation 等由流式管线决定
    const stream = streamOf([frame('meta', { protocol_version: 2, from: FROM, to: TO, bucket_width_ms: null, target_points: null }), frame('done', doneFrame)])
    // When / Then
    const events = await collect(stream)
    expect(events[0]).toMatchObject({ type: 'meta', data: { protocol_version: 2, bucket_width_ms: null, target_points: null } })
  })

  it.each([
    ['tampered aggregation', [frame('meta', metaV1), frame('section', { ...bandSection, aggregation: 'average' }), frame('done', doneFrame)]],
    ['unknown event type', [frame('meta', metaV2), raw('{"type":"progress","data":{}}\n'), frame('done', doneFrame)]],
    ['malformed JSON line', [frame('meta', metaV2), raw('{"type":"section","data":\n'), frame('done', doneFrame)]],
    ['unknown protocol version', [frame('meta', { ...metaV2, protocol_version: 3 }), frame('done', doneFrame)]],
  ])('rejects %s with DetailStreamError(invalid_event)', async (_label, chunks) => {
    await rejectsWith(streamOf(chunks as readonly Uint8Array[]), 'invalid_event')
  })

  it('keeps the 4 MiB single-line budget at its original threshold', async () => {
    // 恰好 4194304 字节（不含换行）的 meta 行必须在预算内通过
    const skeleton = JSON.stringify({ type: 'meta', data: { ...metaV1, pad: '' } })
    const exact = JSON.stringify({ type: 'meta', data: { ...metaV1, pad: 'x'.repeat(4 * 1024 * 1024 - skeleton.length) } })
    expect(encoder.encode(exact).byteLength).toBe(4 * 1024 * 1024)
    const events = await collect(streamOf([raw(exact + '\n'), frame('done', doneFrame)]))
    expect(events.map(event => event.type)).toEqual(['meta', 'done'])
    // 超出 1 字节即触发 line_budget
    const oversized = JSON.stringify({ type: 'meta', data: { ...metaV1, pad: 'x'.repeat(4 * 1024 * 1024 - skeleton.length + 1) } })
    expect(encoder.encode(oversized).byteLength).toBe(4 * 1024 * 1024 + 1)
    await rejectsWith(streamOf([raw(oversized + '\n'), frame('done', doneFrame)]), 'line_budget')
  })

  it('keeps the 128 MiB total-byte budget at its original threshold', async () => {
    // Given：单块 128MiB+1 字节且无换行，首个 read 即越过总字节预算
    await rejectsWith(streamOf([new Uint8Array(128 * 1024 * 1024 + 1)]), 'stream_budget')
  })
})
