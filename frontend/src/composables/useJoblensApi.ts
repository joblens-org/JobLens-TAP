/**
 * useJoblensApi() — JobLens API 通用封装 composable
 *
 * 封装 JobLens API 函数，提供统一的 loading/error/data 状态管理，
 * 支持 AbortController 请求取消。
 *
 * 使用方式:
 *   const { data, loading, error, execute } = useJoblensApi()
 *   await execute(() => getClusters())
 *
 * 也可以直接按需使用:
 *   const { data, loading, execute } = useJoblensApi<HtcJob[]>()
 *   await execute(() => getHtcJobs({ cluster_name: 'Beijing' }))
 */

import { ref, readonly, type Ref } from 'vue'
import type { AxiosError } from 'axios'
import { extractErrorMessage } from '@/utils/errors'

/**
 * useJoblensApi 配置选项
 */
export interface UseJoblensApiOptions<T> {
  /** 初始数据 */
  initialData?: T | null
}

/**
 * useJoblensApi 返回值
 */
export interface UseJoblensApiReturn<T> {
  /** 响应数据 */
  data: Ref<T | null>
  /** 加载状态 */
  loading: Ref<boolean>
  /** 错误信息 */
  error: Ref<string | null>
  /** 错误对象 */
  errorObj: Ref<Error | AxiosError | null>
  /** 执行 API 调用 */
  execute: (fn: () => Promise<T>) => Promise<T | null>
  /** 取消当前请求 */
  abort: () => void
  /** 重置状态 */
  reset: () => void
}

/**
 * JobLens API 通用封装
 *
 * 提供统一的 loading/error/data 状态管理。
 * 支持 AbortController 取消请求。
 *
 * @param options - 配置选项
 * @returns 响应式状态和执行方法
 *
 * @example
 * // 基本用法
 * const { data, loading, error, execute } = useJoblensApi<ClusterInfo[]>()
 * await execute(() => getClusters())
 *
 * @example
 * // 带选项的用法
 * const { data, loading, execute } = useJoblensApi<HtcJob[]>({
 *   immediate: false,
 *   initialData: []
 * })
 */
export function useJoblensApi<T = unknown>(
  options: UseJoblensApiOptions<T> = {}
): UseJoblensApiReturn<T> {
  const { initialData = null } = options

  // ── 响应式状态 ──

  const data = ref<T | null>(initialData) as Ref<T | null>
  const loading = ref(false)
  const error = ref<string | null>(null)
  const errorObj = ref<Error | AxiosError | null>(null)

  // ── AbortController ──

  let abortController: AbortController | null = null

  /**
   * 取消当前正在进行的请求
   */
  function abort(): void {
    if (abortController) {
      abortController.abort()
      abortController = null
    }
  }

  /**
   * 重置所有状态
   */
  function reset(): void {
    data.value = initialData
    loading.value = false
    error.value = null
    errorObj.value = null
  }

  /**
   * 执行 API 调用
   *
   * @param fn - 返回 Promise<T> 的异步函数
   * @returns 响应数据，失败时返回 null
   */
  async function execute(fn: () => Promise<T>): Promise<T | null> {
    // 取消之前的请求
    abort()

    // 创建新的 AbortController
    abortController = new AbortController()

    loading.value = true
    error.value = null
    errorObj.value = null

    try {
      // 注意: 实际的 abort 信号需要传递给 axios 请求配置
      // 但 JobLens API 函数内部使用 apiClient，不直接暴露 abort 信号
      // 这里提供 abort() 方法作为预留接口，后续可扩展
      const result = await fn()
      data.value = result
      return result
    } catch (err) {
      const axiosError = err as AxiosError

      // 忽略取消请求的错误
      if (axiosError.code === 'ERR_CANCELED' || axiosError.name === 'CanceledError') {
        return null
      }

      // 提取错误信息（统一映射为友好提示，兼容业务错误 / HTTP 错误 / 网络错误）
      const message = extractErrorMessage(axiosError, 'Unknown error')

      error.value = message
      errorObj.value = axiosError
      return null
    } finally {
      loading.value = false
      abortController = null
    }
  }

  return {
    data,
    loading: readonly(loading),
    error: readonly(error),
    errorObj: readonly(errorObj),
    execute,
    abort,
    reset,
  }
}
