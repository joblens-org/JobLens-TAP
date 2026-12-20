/**
 * 统一错误处理模块
 *
 * 背景：
 *   JobLens 后端几乎所有业务接口都返回 HTTP 200，真正的成功/失败信息
 *   放在响应体的 status 字段里（envelope: { status, msg, data }）。
 *   此外还有两类异常：
 *     - HTTP 异常（FastAPI HTTPException，如 401/500/501）
 *     - 网络层异常（axios，后端根本没响应）
 *
 * 本模块把这三类异常统一映射为「友好的英文用户提示」，避免把技术错误串
 * （如 "Get user xxx jobs failed: connection refused"）或裸 JSON 直接暴露给用户。
 *
 * 技术细节只保留在 console 日志中，供排查用。
 */

import { ElMessage } from 'element-plus'
import type { AxiosError } from 'axios'

// ============================================================
// 业务状态码映射（后端 envelope 的 status 字段）
// ============================================================

/**
 * 业务状态码 → 友好英文提示
 *
 * 状态码来源见 backend/status.py（PluginStatus）与 backend/router.py 中的硬编码字符串。
 */
export const JOBLENS_STATUS_MESSAGES: Record<string, string> = {
  // 通用
  '400': 'Invalid request parameters. Please check your input and try again.',
  '404': 'No data available yet.',
  '500': 'The server encountered an error. Please try again later.',
  // JobLens 专用（J 系列）
  J01: 'The job no longer exists or has been removed.',
  J02: 'Failed to start monitoring for this job. Please try again later.',
  J03: 'Unsupported job type.',
  J04: 'The monitoring worker node is currently unavailable.',
  J05: 'The job has stopped, but its monitoring record is still available.',
  J06: 'No monitoring record found for this job.',
  J07: 'The scheduler is temporarily unavailable. Please try again shortly.',
}

// ============================================================
// HTTP 状态码映射（FastAPI HTTPException）
// ============================================================

/** HTTP 状态码 → 友好英文提示（键为字符串形式的状态码） */
export const HTTP_STATUS_MESSAGES: Record<string, string> = {
  '400': 'Bad request. Please check your input.',
  '401': 'Your session has expired. Please log in again.',
  '403': 'You do not have permission to perform this action.',
  '404': 'The requested resource was not found.',
  '422': 'Some request fields are invalid. Please check your input.',
  '500': 'The server encountered an internal error.',
  '501': 'This feature is not available in the current authentication mode.',
  '502': 'The upstream service is temporarily unavailable. Please try again later.',
  '503': 'The service is temporarily unavailable. Please try again later.',
  '504': 'The server took too long to respond. Please try again.',
}

// ============================================================
// 网络层错误映射（axios 错误码）
// ============================================================

/** axios 错误码 → 友好英文提示 */
export const NETWORK_ERROR_MESSAGES: Record<string, string> = {
  ERR_NETWORK: 'Cannot reach the server. Please check your network connection.',
  ECONNABORTED: 'The request timed out. Please try again.',
  ETIMEDOUT: 'The request timed out. Please try again.',
  ERR_CANCELED: 'The request was cancelled.',
  ERR_BAD_RESPONSE: 'The server returned an unexpected response. Please try again.',
}

// ============================================================
// 业务错误类型
// ============================================================

/**
 * 业务错误 —— 后端返回 HTTP 200，但 envelope 的 status 字段表示失败。
 *
 * 由 api/joblens.ts 的 unwrap 函数在检测到失败状态码时抛出，
 * 让调用方能够通过统一的 catch 逻辑感知「静默失败」。
 */
export class JoblensApiError extends Error {
  /** 后端返回的业务状态码，如 "500"、"J01" */
  readonly status: string

  constructor(status: string, message: string) {
    super(message)
    this.name = 'JoblensApiError'
    this.status = status
  }
}

// ============================================================
// 状态码判定
// ============================================================

/** 成功状态码集合 */
const SUCCESS_STATUSES = new Set(['200', 'S00'])

/**
 * 软状态码集合 —— 属于正常业务分支，不应视为错误。
 *
 * "404"：query_job 无作业 / job_monitor_data 无采集数据时返回，前端需据此
 *        展示空状态或触发采集，而不是弹错误。
 * "J05"：job_is_exist 返回「作业已停止但有记录」，前端据此展示历史记录。
 */
const SOFT_STATUSES = new Set(['404', 'J05'])

/**
 * 判断业务状态码是否为「明确的错误」
 *
 * 仅当状态码既不是成功、也不是软状态码时，才视为错误。
 *
 * @param status - envelope 中的 status 字段
 */
export function isBusinessErrorStatus(status: unknown): boolean {
  if (status == null) return false
  const s = String(status)
  if (SUCCESS_STATUSES.has(s)) return false
  if (SOFT_STATUSES.has(s)) return false
  return true
}

// ============================================================
// 消息提取
// ============================================================

/**
 * 从若干候选中取第一个非空字符串
 */
function pickMessage(...candidates: unknown[]): string | undefined {
  for (const candidate of candidates) {
    if (typeof candidate === 'string' && candidate.trim() !== '') {
      return candidate.trim()
    }
  }
  return undefined
}

/**
 * 从响应体中提取后端原始消息
 *
 * 兼容三种格式：
 *   - 后端 envelope 的 msg 字段
 *   - 通用 message 字段
 *   - FastAPI HTTPException 的 detail 字段（仅当其为字符串时）
 *
 * @param data - 响应体（可能为 envelope、FastAPI 错误对象或 null）
 */
export function extractRawMessage(data: unknown): string | undefined {
  if (data == null || typeof data !== 'object') {
    return undefined
  }
  const payload = data as Record<string, unknown>
  return pickMessage(payload.msg, payload.message, payload.detail)
}

/**
 * 将业务状态码映射为友好提示
 *
 * 优先级：
 *   1. 已知业务状态码的友好文案（忽略后端技术 msg）
 *   2. 已知 HTTP 状态码的友好文案
 *   3. 后端原始消息（后端可能返回了有意义的英文）
 *   4. 兜底文案
 *
 * @param status - 业务状态码或 HTTP 状态码
 * @param rawMsg - 后端原始消息（用于日志和兜底展示）
 * @param fallback - 最终兜底文案
 */
export function getFriendlyStatusMessage(
  status: unknown,
  rawMsg?: string,
  fallback = 'An unexpected error occurred. Please try again.'
): string {
  const s = String(status ?? '')
  const businessMessage = JOBLENS_STATUS_MESSAGES[s]
  if (businessMessage) return businessMessage
  const httpMessage = HTTP_STATUS_MESSAGES[s]
  if (httpMessage) return httpMessage
  if (rawMsg) return rawMsg
  return fallback
}

/**
 * 从任意错误对象中提取友好英文提示
 *
 * 兼容：JoblensApiError、AxiosError、普通 Error、字符串。
 *
 * @param error - 捕获到的错误对象
 * @param fallback - 无法识别时的兜底文案
 */
export function extractErrorMessage(
  error: unknown,
  fallback = 'An unexpected error occurred. Please try again.'
): string {
  if (error == null) return fallback

  // 1. 业务错误
  if (error instanceof JoblensApiError) {
    return getFriendlyStatusMessage(error.status, error.message, fallback)
  }

  // 2. AxiosError（HTTP 错误 + 网络错误）
  const axiosError = error as AxiosError
  if (axiosError.isAxiosError) {
    const status = axiosError.response?.status
    const rawMsg = extractRawMessage(axiosError.response?.data)

    // HTTP 状态码错误（4xx/5xx）
    if (status != null && status !== 200) {
      return HTTP_STATUS_MESSAGES[String(status)] || rawMsg || fallback
    }

    // 网络层错误
    const code = axiosError.code
    if (code && NETWORK_ERROR_MESSAGES[code]) {
      return NETWORK_ERROR_MESSAGES[code]
    }

    if (rawMsg) return rawMsg
    return fallback
  }

  // 3. 普通 Error
  if (error instanceof Error && error.message) {
    return error.message
  }

  // 4. 字符串
  if (typeof error === 'string' && error.trim() !== '') {
    return error
  }

  return fallback
}

// ============================================================
// 展示封装
// ============================================================

/**
 * 以 ElMessage 弹窗展示错误（技术细节保留在 console）
 *
 * @param error - 捕获到的错误对象
 * @param fallback - 无法识别时的兜底文案
 */
export function showError(
  error: unknown,
  fallback = 'An unexpected error occurred. Please try again.'
): void {
  // 技术细节只进 console，不进用户界面
  console.error('[JobLens] ', error)
  ElMessage.error(extractErrorMessage(error, fallback))
}

/**
 * 以 ElMessage 弹窗展示业务错误（后端 HTTP 200 + status 字段表示失败）
 *
 * @param status - 业务状态码
 * @param rawMsg - 后端原始消息
 * @param fallback - 兜底文案
 */
export function showBusinessError(
  status: unknown,
  rawMsg?: string,
  fallback = 'An unexpected error occurred. Please try again.'
): void {
  console.error(`[JobLens] business error: status=${String(status)} msg=${rawMsg ?? ''}`)
  ElMessage.error(getFriendlyStatusMessage(status, rawMsg, fallback))
}
