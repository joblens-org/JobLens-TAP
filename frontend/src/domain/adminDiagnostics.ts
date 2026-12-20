export interface OperationDiagnostic {
  kind: string
  successCount: number | null
  errorCount: number | null
  activeCount: number | null
  lastDurationMs: number | null
}

export interface CollectorDiagnostic {
  name: string
  scope: string
  periodMs: number | null
  state: string
  hasError: boolean | null
  lastError: string
  operations: OperationDiagnostic[]
}

export interface WriterDiagnostic {
  name: string
  callCount: number | null
  errorCount: number | null
  meanMs: number | null
  minMs: number | null
  maxMs: number | null
}

function record(value: unknown): Record<string, unknown> | null {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : null
}

function metric(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : null
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : ''
}

export function collectorDiagnostics(data: unknown): CollectorDiagnostic[] {
  const collectors = record(data)?.collectors
  if (!Array.isArray(collectors)) return []
  return collectors.flatMap(value => {
    const collector = record(value)
    if (!collector) return []
    const source = record(collector.operations)
    const operations = ['init', 'deinit', 'callback', 'collect', 'write'].flatMap(kind => {
      const operation = record(source?.[kind])
      if (!operation) return []
      const successCount = metric(operation.success_count)
      const errorCount = metric(operation.error_count)
      return [{
        kind, successCount, errorCount,
        activeCount: metric(operation.active_count),
        lastDurationMs: successCount === 0 && errorCount === 0 ? null : metric(operation.last_duration_ms),
      }]
    })
    return [{
      name: text(collector.name) || '未知采集器',
      scope: text(collector.scope), periodMs: metric(collector.period_ms),
      state: text(collector.state),
      hasError: typeof collector.has_error === 'boolean' ? collector.has_error : null,
      lastError: text(collector.last_error), operations,
    }]
  })
}

export function writerDiagnostics(data: unknown): WriterDiagnostic[] {
  const writers = record(data)?.writers_perf
  if (!Array.isArray(writers)) return []
  return writers.flatMap(value => {
    const writer = record(value)
    if (!writer) return []
    const callCount = metric(writer.call_cnt)
    const milliseconds = (value: unknown) => {
      const microseconds = metric(value)
      return callCount === 0 || microseconds == null ? null : microseconds / 1000
    }
    return [{
      name: text(writer.name) || '未知写入器', callCount,
      errorCount: metric(writer.err_cnt),
      meanMs: milliseconds(writer.mean_us), minMs: milliseconds(writer.min_us), maxMs: milliseconds(writer.max_us),
    }]
  })
}
