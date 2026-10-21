import { readonly, ref } from 'vue'

/**
 * 全局服务可用性提示。
 *
 * 触发条件（由 api/index.ts 的拦截器写入）：
 *   - HTTP 502/503/504：网关或后端不可用；
 *   - 网络层错误（无 response）：后端不可达/超时；
 *   - 业务状态 J07：调度器依赖暂不可用。
 *
 * 展示原则：
 *   - 只显示功能名和通用原因，不暴露依赖名、地址或错误细节；
 *   - 同一时间只保留一条全局提示，避免每个失败请求都弹 toast；
 *   - 60 秒无新失败自动隐藏；同一接口恢复成功或失败 5 秒后任一成功请求可提前清除。
 */

type FailureKind = 'http' | 'network' | 'business'

const AUTO_CLEAR_MS = 60_000
const RECOVERY_GRACE_MS = 5_000

const unavailable = ref(false)
const detail = ref('')
const lastFailureAt = ref(0)
const lastFailedPath = ref('')

let clearTimer: ReturnType<typeof setTimeout> | null = null

/** 把 API 路径映射为面向用户的功能名（不暴露内部依赖）。 */
export function describeApiFeature(path: string): string {
  const value = String(path || '').toLowerCase()
  if (value.includes('job_monitor_data') || value.includes('job_is_monitoring') || value.includes('job_is_exist')) {
    return 'Job detail'
  }
  if (value.includes('query_job')) return 'Job list'
  if (value.includes('query_services')) return 'Service list'
  if (value.includes('query_clusters')) return 'Cluster list'
  if (value.includes('user_groups')) return 'User groups'
  if (value.includes('monitor_record') || value.includes('user_records') || value.includes('is_recorded')) {
    return 'Monitoring history'
  }
  if (value.includes('admin')) return 'Admin overview'
  if (value.includes('dashboard')) return 'Dashboard'
  if (value.includes('agent')) return 'Agent API'
  if (value.includes('auth')) return 'Sign-in'
  return 'Backend service'
}

function failureText(kind: FailureKind, status?: number): string {
  if (kind === 'network') {
    return 'cannot reach the backend. Please check the network and retry.'
  }
  if (kind === 'business') {
    return 'is temporarily unavailable because a backend dependency is down. Some data may be incomplete. Please retry.'
  }
  return `is temporarily unavailable (HTTP ${status ?? 503}). Some data may be incomplete. Please retry.`
}

function clearTimerIfNeeded(): void {
  if (clearTimer !== null) {
    clearTimeout(clearTimer)
    clearTimer = null
  }
}

/** 标记服务不可用；重复调用会刷新提示内容和自动隐藏计时。 */
export function markServiceUnavailable(path: string, kind: FailureKind = 'http', status?: number): void {
  const feature = describeApiFeature(path)
  detail.value = `${feature} ${failureText(kind, status)}`
  lastFailedPath.value = String(path || '')
  lastFailureAt.value = Date.now()
  unavailable.value = true

  clearTimerIfNeeded()
  clearTimer = setTimeout(() => {
    unavailable.value = false
    clearTimer = null
  }, AUTO_CLEAR_MS)
}

/**
 * 标记一次成功请求。仅在同一接口恢复、或失败已过去一段冷静期后清除，
 * 避免并发请求中一个成功就过早掩盖仍然存在的故障。
 */
export function markServiceAvailable(path: string): void {
  if (!unavailable.value) return
  const samePath = String(path || '') === lastFailedPath.value
  if (!samePath && Date.now() - lastFailureAt.value < RECOVERY_GRACE_MS) return
  clearServiceUnavailable()
}

/** 立即清除提示（恢复确认或测试使用）。 */
export function clearServiceUnavailable(): void {
  unavailable.value = false
  clearTimerIfNeeded()
}

/** 组件侧只读访问。 */
export function useServiceAvailability() {
  return {
    unavailable: readonly(unavailable),
    detail: readonly(detail),
    clear: clearServiceUnavailable,
  }
}
