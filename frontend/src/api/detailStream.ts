import { readDetailStream, DetailStreamError, type DetailEvent } from '@/domain/detailStream'
import type { JobMonitorDataQuery } from './joblens'
import { getCsrfTokenSync, startLogin } from './auth'

/**
 * v2 图级查询描述（与后端 ChartRequest 契约对齐，todo #4）：
 * outputs 为 {output: section} 映射；图窗口 [from, to] 必须落在顶层
 * [start_time, end_time] 内；mode=auto 需同时携带正 bucket_width_ms 与 target_points。
 */
export interface ChartRequestWire {
  readonly chart_id: string
  readonly outputs: Readonly<Record<string, string>>
  readonly metrics?: readonly string[]
  readonly from: string
  readonly to: string
  readonly bucket_width_ms?: number | null
  readonly target_points?: number | null
  readonly mode?: 'auto' | 'raw' | 'bucket'
}

/** legacy 平铺请求（outputs/sections/max_points）或 v2 charts 请求（二选一）。 */
export type DetailQuery = JobMonitorDataQuery & { readonly outputs?: string[]; readonly max_points?: number; readonly charts?: readonly ChartRequestWire[] }
let redirecting = false
export async function* streamMonitorData(query: DetailQuery, signal: AbortSignal): AsyncGenerator<DetailEvent> {
  const controller = new AbortController()
  const abort = () => controller.abort(signal.reason)
  signal.addEventListener('abort', abort, { once: true })
  if (signal.aborted) abort()
  const deadline = setTimeout(() => controller.abort(new DetailStreamError('timeout')), 120000)
  const base = import.meta.env.VITE_API_BASE_URL || `${import.meta.env.BASE_URL.replace(/\/$/, '')}/api/v2`
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Accept: 'application/x-ndjson' }
  const csrf = getCsrfTokenSync()
  if (csrf) headers['X-CSRF-Token'] = csrf
  try {
    const response = await fetch(`${base}/joblens/job_monitor_data/stream`, {
      method: 'POST', credentials: 'include', headers, body: JSON.stringify(query), signal: controller.signal,
    })
    if (response.status === 401 && !redirecting) {
      redirecting = true
      window.dispatchEvent(new CustomEvent('auth:unauthorized'))
      startLogin()
    }
    if (!response.ok) throw new DetailStreamError(`http_${response.status}`, `Request failed (${response.status})`)
    if (!response.headers.get('content-type')?.includes('application/x-ndjson') || !response.body) throw new DetailStreamError('invalid_content_type')
    yield* readDetailStream(response.body, { signal: controller.signal })
  } finally {
    clearTimeout(deadline)
    signal.removeEventListener('abort', abort)
    controller.abort()
  }
}
