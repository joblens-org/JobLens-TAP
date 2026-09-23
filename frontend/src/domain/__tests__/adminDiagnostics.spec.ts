import { describe, expect, it } from 'vitest'
import { collectorDiagnostics, writerDiagnostics } from '@/domain/adminDiagnostics'

describe('node diagnostic performance', () => {
  it('keeps collector operation counters and millisecond durations separate by operation', () => {
    const rows = collectorDiagnostics({ collectors: [{ name: 'cpumem_collector', scope: 'job', period_ms: 1000, state: 'scheduled', has_error: false, last_error: '', operations: {
      init: { success_count: 1, error_count: 0, active_count: 0, last_duration_ms: 0.5 },
      callback: { success_count: 9, error_count: 1, active_count: 2, last_duration_ms: 3.25 },
      collect: { success_count: 8, error_count: 2, active_count: 1, last_duration_ms: 1.75 },
      write: { success_count: 7, error_count: 3, active_count: 0, last_duration_ms: 0 },
      vendor_extension: { future_count: 20 },
    } }] })
    expect(rows[0]).toMatchObject({ name: 'cpumem_collector', scope: 'job', periodMs: 1000, state: 'scheduled', hasError: false })
    expect(rows[0]?.operations).toEqual([
      { kind: 'init', successCount: 1, errorCount: 0, activeCount: 0, lastDurationMs: 0.5 },
      { kind: 'callback', successCount: 9, errorCount: 1, activeCount: 2, lastDurationMs: 3.25 },
      { kind: 'collect', successCount: 8, errorCount: 2, activeCount: 1, lastDurationMs: 1.75 },
      { kind: 'write', successCount: 7, errorCount: 3, activeCount: 0, lastDurationMs: 0 },
    ])
  })

  it('does not turn missing or unmeasured operation statistics into zero', () => {
    const rows = collectorDiagnostics({ collectors: [{ name: 'new_collector', operations: {
      init: { success_count: 0, error_count: 0, active_count: 0, last_duration_ms: 0 },
      collect: { error_count: 1, last_duration_ms: 4.5 },
    } }] })
    expect(rows[0]?.operations).toEqual([
      { kind: 'init', successCount: 0, errorCount: 0, activeCount: 0, lastDurationMs: null },
      { kind: 'collect', successCount: null, errorCount: 1, activeCount: null, lastDurationMs: 4.5 },
    ])
    expect(collectorDiagnostics({ collectors: null })).toEqual([])
  })

  it('reads WriterPerfCount counters and converts microseconds to milliseconds without mixing errors into calls', () => {
    expect(writerDiagnostics({ status: 'ok', writers_perf: [{ name: 'es_writer', call_cnt: 123, err_cnt: 4, mean_us: 2500, min_us: 500, max_us: 8000, variance: 100 }] })).toEqual([
      { name: 'es_writer', callCount: 123, errorCount: 4, meanMs: 2.5, minMs: 0.5, maxMs: 8 },
    ])
  })

  it('keeps empty or malformed writer evidence unknown instead of inventing healthy zeroes', () => {
    expect(writerDiagnostics({ status: 'ok', writers_perf: [{ name: 'unused', call_cnt: 0, err_cnt: 0, mean_us: 0, min_us: 0, max_us: 0 }] })).toEqual([
      { name: 'unused', callCount: 0, errorCount: 0, meanMs: null, minMs: null, maxMs: null },
    ])
    expect(writerDiagnostics({ writers_perf: [{ name: 'invalid', call_cnt: null, err_cnt: '0', mean_us: -1 }] })).toEqual([
      { name: 'invalid', callCount: null, errorCount: null, meanMs: null, minMs: null, maxMs: null },
    ])
    expect(writerDiagnostics({ future_shape: [] })).toEqual([])
  })
})
