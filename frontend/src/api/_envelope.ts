/**
 * API envelope 解包 helper（业务错误检测 + 多层 data 解包）。
 */
import type { AxiosResponse } from 'axios'

import { JoblensApiError, isBusinessErrorStatus, extractRawMessage } from '../utils/errors'
import type { ApiEnvelope } from './types'

export function assertNotBusinessError(response: AxiosResponse): void {
  const payload = response.data as Record<string, unknown> | null
  const status = payload?.status
  if (isBusinessErrorStatus(status)) {
    throw new JoblensApiError(String(status), extractRawMessage(payload) ?? '')
  }
}

export function unwrapValue<T>(value: unknown): T {
  let current = value
  while (current && typeof current === 'object' && 'data' in current) {
    current = (current as ApiEnvelope<unknown>).data
  }
  return current as T
}

export function unwrapData<T>(response: AxiosResponse<ApiEnvelope<T>>): T {
  assertNotBusinessError(response)
  return unwrapValue<T>(response.data)
}

export function unwrapArray<T>(response: AxiosResponse<ApiEnvelope<unknown>>): T[] {
  assertNotBusinessError(response)
  const value = unwrapValue<unknown>(response.data)
  if (Array.isArray(value)) return value as T[]
  if (!value || typeof value !== 'object') return []
  const record = value as Record<string, unknown>
  for (const key of ['services', 'items', 'clusters']) {
    if (Array.isArray(record[key])) return record[key] as T[]
  }
  return []
}
