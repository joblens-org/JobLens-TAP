import { describe, it, expect } from 'vitest'
import { readDetailStream } from '../detailStream'

const meta = { type: 'meta', data: { protocol_version: 1, from: '2026-09-12T00:00:00Z', to: '2026-09-12T01:00:00Z' } }
const done = { type: 'done', data: { complete: true, truncated: false, stop_reason: '', returned: 1 } }
function body(messages: readonly unknown[]) {
  const bytes = new TextEncoder().encode(messages.map(m => JSON.stringify(m)).join('\n'))
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (const byte of bytes) controller.enqueue(new Uint8Array([byte]))
      controller.close()
    },
  })
}
describe('detail stream boundary', () => {
  it('returns a typed error when JSON is malformed', async () => {
    const stream = new ReadableStream<Uint8Array>({ start(controller) { controller.enqueue(new TextEncoder().encode('{bad}\n')); controller.close() } })
    const consume = async () => { for await (const _event of readDetailStream(stream)) { /* 消费至协议边界 */ } }
    await expect(consume()).rejects.toMatchObject({ kind: 'invalid_event' })
  })
  it('decodes split UTF8 when a section precedes done', async () => {
    // Given：每字节一个网络块，包括中文与末行无换行。
    const stream = body([meta, { type: 'section', data: { output: 'job_cpu', section: 'resources', mode: 'merge', entity: { collector: 'cpumem', cluster: 'c', host: '节点' }, payload: { timestamp: ['2026-09-12T00:00:01Z'], value: [4], hostname: '节点' } } }, done])
    const types: string[] = []
    // When
    for await (const event of readDetailStream(stream)) types.push(event.type)
    // Then
    expect(types).toEqual(['meta', 'section', 'done'])
  })
  it.each([
    [meta], [meta, { type: 'unknown', data: {} }], [done], [meta, done, done],
    [meta, { type: 'error', data: { kind: 'upstream', message: 'broken' } }],
  ])('rejects incomplete or invalid protocol when consuming %j', async (...messages) => {
    // Given
    const stream = body(messages)
    // When
    const consume = async () => { for await (const _event of readDetailStream(stream)) { /* 消费至边界 */ } }
    // Then
    await expect(consume()).rejects.toBeInstanceOf(Error)
  })
  it('rejects an oversized line before parsing when budget is exceeded', async () => {
    // Given
    const stream = body([meta])
    // When
    const consume = async () => { for await (const _event of readDetailStream(stream, { maxLineBytes: 16 })) { /* 消费 */ } }
    // Then
    await expect(consume()).rejects.toMatchObject({ kind: 'line_budget' })
  })
})
