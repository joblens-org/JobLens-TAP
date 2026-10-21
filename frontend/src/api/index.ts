/**
 * Axios 实例 — JobLens 前端统一请求客户端
 *
 * 设计原则:
 *   1. 使用 HttpOnly session cookie 认证，前端不接触任何凭证
 *   2. 401 响应触发自动重定向到 /auth/external/start?next={currentPath}
 *   3. 不注入 Authorization 头，不注入 jwtToken 参数
 *   4. 不使用 localStorage 存取凭证
 *   5. 不依赖 若依/Vuex/Element UI
 *
 * 参考: .omo/evidence/task-19-unauth-redirect.txt
 */

import axios from 'axios'
import type { AxiosInstance, AxiosError, InternalAxiosRequestConfig, AxiosResponse } from 'axios'
import { normalizeSuccess, normalizeError } from './adapter'
import { getApiBaseUrl } from './runtimeConfig'
import { getCsrfToken } from './auth'
import { markServiceAvailable, markServiceUnavailable } from '../composables/useServiceAvailability'

type CsrfRequestConfig = InternalAxiosRequestConfig & {
  _csrfRetried?: boolean
  _csrfToken?: string
}

/** 防止 401 重复重定向的模块级标记 */
let isRedirecting = false

/** CSRF 403 恢复：共享一次并发 token 刷新（single-flight）的模块级 promise */
let csrfRefreshPromise: Promise<string> | null = null

// 站点部署前缀（Vite base，如 /joblens），仅用于登录跳转等站点内导航。
// API 基址见 runtimeConfig.ts（运行时注入优先），auth 仍按此前缀拼装。
const SITE_BASE = import.meta.env.BASE_URL.replace(/\/$/, '')

/**
 * 同步获取内存中的 CSRF Token（用于请求拦截器）
 * 返回 null 表示 CSRF 未启用或未初始化
 */
function getCsrfTokenSync(): string | null {
  return window.__csrfToken || null
}

/**
 * 共享一次并发 token 刷新：多个并发 CSRF 403 只会触发一次 GET /auth/csrf。
 * getCsrfToken 成功后已同步更新 window.__csrfToken，重试请求会自动带新 token。
 */
function refreshCsrfToken(): Promise<string> {
  if (!csrfRefreshPromise) {
    csrfRefreshPromise = getCsrfToken().finally(() => {
      csrfRefreshPromise = null
    })
  }
  return csrfRefreshPromise
}

/** 仅精确识别后端「CSRF validation failed」403，普通 403 不得刷新/重试。 */
function isCsrfValidationFailure(body: unknown): boolean {
  return (
    !!body &&
    typeof body === 'object' &&
    (body as Record<string, unknown>).detail === 'CSRF validation failed'
  )
}

/** 把 HTTP 错误响应归一为旧 envelope 并转 resolved，让旧业务分支照常处理。 */
function toResolvedEnvelope(error: AxiosError): Promise<AxiosResponse> {
  const httpStatus = error.response?.status ?? 500
  const normalized = normalizeError(httpStatus, error.response?.data)
  return Promise.resolve({ ...(error.response as AxiosResponse), data: normalized })
}

/** 创建 Axios 实例 */
const apiClient: AxiosInstance = axios.create({
  // API 基址：运行时配置优先（部署仓经容器环境注入，如 /joblens/api/v2），
  // 缺省回退 Vite base 推导的同源前缀；开发环境由 Vite proxy 代理到本地后端。
  baseURL: getApiBaseUrl(),
  // 60 秒超时，与旧版 request.js 保持一致
  timeout: 60000,
  // 关键: 浏览器自动在所有同源请求中携带 cookie
  withCredentials: true,
  headers: {
    'Content-Type': 'application/json;charset=utf-8'
  }
})

// ============================================================
// 请求拦截器
// ============================================================

apiClient.interceptors.request.use(
  (config: InternalAxiosRequestConfig) => {
    // 不注入 Authorization 头 — session cookie 由浏览器自动携带
    // 不注入 jwtToken 参数 — 后端从 session 获取用户身份
    // 不注入 Ink-Token / Ink-Username 头 — 旧版遗留

    // 可选: 对 state-changing 方法注入 CSRF token
    const csrfToken = getCsrfTokenSync()
    const csrfConfig = config as CsrfRequestConfig
    if (csrfToken && ['post', 'put', 'delete', 'patch'].includes(config.method?.toLowerCase() ?? '')) {
      config.headers['X-CSRF-Token'] = csrfToken
      csrfConfig._csrfToken = csrfToken
    }

    return config
  },
  (error: AxiosError) => {
    console.error('[API] Request interceptor error:', error)
    return Promise.reject(error)
  }
)

// ============================================================
// 响应拦截器 — 401 自动重定向（核心）
// ============================================================

apiClient.interceptors.response.use(
  (response: AxiosResponse) => {
    // 业务级依赖故障（J07）与 HTTP 5xx 一样，需要在页面顶部给出持续提示。
    const appStatus = (response.data as Record<string, unknown> | null)?.status
    if (appStatus === 'J07') {
      markServiceUnavailable(response.config.url ?? '', 'business')
    } else {
      markServiceAvailable(response.config.url ?? '')
    }
    // D6 迁移：把成功响应体归一成旧 envelope，下游消费者无感
    response.data = normalizeSuccess(response.data)
    return response
  },
  (error: AxiosError) => {
    const httpStatus = error.response?.status
    const requestPath = error.config?.url ?? ''

    // 网关/后端不可达或依赖暂不可用：记录全局提示。取消请求不算故障。
    if (httpStatus === 502 || httpStatus === 503 || httpStatus === 504) {
      markServiceUnavailable(requestPath, 'http', httpStatus)
    } else if (!error.response && error.code !== 'ERR_CANCELED') {
      markServiceUnavailable(requestPath, 'network')
    }

    // 401 保持：清用户态 + 重定向登录（不归一）
    if (httpStatus === 401 && !isRedirecting) {
      isRedirecting = true

      const currentPath = window.location.pathname + window.location.search
      const nextParam = encodeURIComponent(currentPath)

      window.dispatchEvent(new CustomEvent('auth:unauthorized'))

      const loginUrl = `${SITE_BASE}/auth/external/start?next=${nextParam}`

      setTimeout(() => {
        window.location.href = loginUrl
        isRedirecting = false
      }, 100)

      return Promise.reject(error)
    }

    // CSRF 403：精确匹配 detail 后共享刷新一次，并把原请求最多重试一次
    if (httpStatus === 403 && isCsrfValidationFailure(error.response?.data)) {
      const config = error.config as CsrfRequestConfig | undefined
      if (config && !config._csrfRetried) {
        config._csrfRetried = true
        // 若该请求发出后已有其他请求刷新过 token，直接复用最新值，避免再次轮换
        // 使另一并发请求刚获得的 token 失效。
        if (config._csrfToken && config._csrfToken !== getCsrfTokenSync()) {
          return apiClient(config)
        }
        return refreshCsrfToken().then(
          () => apiClient(config),
          () => toResolvedEnvelope(error)
        )
      }
    }

    // 其余 4xx/5xx：归一为旧 envelope 并转 resolved，让旧业务分支照常处理
    // （避免 axios reject 吞掉驱动状态机的业务分支，见 Oracle 最高风险评估）
    if (error.response && httpStatus && httpStatus !== 401) {
      return toResolvedEnvelope(error)
    }

    // 网络层错误（无 response）：透传给调用方处理
    return Promise.reject(error)
  }
)

export default apiClient
