import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AxiosResponse, InternalAxiosRequestConfig } from 'axios'

import apiClient from '@/api/index'
import { getCsrfToken } from '@/api/auth'

type AdapterCall = { url: string; method: string; csrf: string | undefined }

const fetchMock = vi.fn()
const originalAdapter = apiClient.defaults.adapter

function readCsrf(config: InternalAxiosRequestConfig): string | undefined {
  const headers = config.headers as unknown as { get?: (name: string) => unknown }
  const viaGet = typeof headers.get === 'function' ? headers.get('X-CSRF-Token') : undefined
  const raw = (config.headers as unknown as Record<string, unknown>)['X-CSRF-Token']
  const value = viaGet ?? raw
  return typeof value === 'string' ? value : undefined
}

function okResponse(config: InternalAxiosRequestConfig, data: unknown): AxiosResponse {
  return {
    data,
    status: 200,
    statusText: 'OK',
    headers: {},
    config,
    request: {}
  } as AxiosResponse
}

function throwHttpError(config: InternalAxiosRequestConfig, status: number, data: unknown): never {
  const response = {
    data,
    status,
    statusText: '',
    headers: {},
    config,
    request: {}
  } as AxiosResponse
  throw Object.assign(new Error(`Request failed with status code ${status}`), {
    isAxiosError: true,
    config,
    response
  })
}

describe('CSRF 403 recovery', () => {
  let calls: AdapterCall[]

  beforeEach(() => {
    calls = []
    fetchMock.mockReset()
    fetchMock.mockImplementation(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/auth/csrf')) {
        return new Response(JSON.stringify({ csrf_token: 'fresh-token' }), { status: 200 })
      }
      throw new Error(`unexpected fetch: ${url}`)
    })
    vi.stubGlobal('window', { __csrfToken: null })
    vi.stubGlobal('fetch', fetchMock)
  })

  afterEach(() => {
    apiClient.defaults.adapter = originalAdapter
    vi.unstubAllGlobals()
  })

  it('getCsrfToken updates window.__csrfToken so later writes send the fresh token', async () => {
    const token = await getCsrfToken()

    expect(token).toBe('fresh-token')
    expect(window.__csrfToken).toBe('fresh-token')
  })

  it('refreshes once and retries a CSRF 403 with the fresh token', async () => {
    window.__csrfToken = 'stale-token'
    apiClient.defaults.adapter = async (config) => {
      const csrf = readCsrf(config)
      calls.push({ url: config.url ?? '', method: config.method ?? '', csrf })
      if (csrf === 'stale-token') throwHttpError(config, 403, { detail: 'CSRF validation failed' })
      return okResponse(config, { status: '200', msg: 'Success!', data: { note: 'hello' } })
    }

    const res = await apiClient.patch('/joblens/monitor_records/7/note', { note: 'hello' })

    expect(res.data).toEqual({ status: '200', msg: 'Success!', data: { note: 'hello' } })
    expect(calls).toEqual([
      { url: '/joblens/monitor_records/7/note', method: 'patch', csrf: 'stale-token' },
      { url: '/joblens/monitor_records/7/note', method: 'patch', csrf: 'fresh-token' }
    ])
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(window.__csrfToken).toBe('fresh-token')
  })

  it('shares a single refresh across concurrent CSRF 403 failures', async () => {
    window.__csrfToken = 'stale-token'
    apiClient.defaults.adapter = async (config) => {
      const csrf = readCsrf(config)
      calls.push({ url: config.url ?? '', method: config.method ?? '', csrf })
      if (csrf === 'stale-token') throwHttpError(config, 403, { detail: 'CSRF validation failed' })
      return okResponse(config, { status: '200', msg: 'Success!', data: { archived: true } })
    }

    const results = await Promise.all([
      apiClient.patch('/joblens/monitor_records/1/archive', { archived: true }),
      apiClient.patch('/joblens/monitor_records/2/archive', { archived: true }),
      apiClient.patch('/joblens/monitor_records/3/archive', { archived: true })
    ])

    expect(results.every((r) => r.data.status === '200')).toBe(true)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(calls.filter((call) => call.csrf === 'fresh-token')).toHaveLength(3)
  })

  it('reuses a refreshed token when an older CSRF 403 response arrives late', async () => {
    window.__csrfToken = 'stale-token'
    let issuedTokens = 0
    fetchMock.mockImplementation(async (input: RequestInfo | URL) => {
      if (String(input).endsWith('/auth/csrf')) {
        issuedTokens += 1
        return new Response(JSON.stringify({ csrf_token: `fresh-token-${issuedTokens}` }), { status: 200 })
      }
      throw new Error(`unexpected fetch: ${String(input)}`)
    })

    let releaseLateResponse!: () => void
    const lateResponseGate = new Promise<void>((resolve) => {
      releaseLateResponse = resolve
    })
    let staleRequests = 0
    apiClient.defaults.adapter = async (config) => {
      const csrf = readCsrf(config)
      calls.push({ url: config.url ?? '', method: config.method ?? '', csrf })
      if (csrf === 'stale-token') {
        staleRequests += 1
        if (staleRequests === 2) await lateResponseGate
        throwHttpError(config, 403, { detail: 'CSRF validation failed' })
      }
      if (!csrf) throw new Error('missing CSRF token in test request')
      return okResponse(config, { status: '200', msg: 'Success!', data: { note: csrf } })
    }

    const first = apiClient.patch('/joblens/monitor_records/1/note', { note: 'first' })
    const late = apiClient.patch('/joblens/monitor_records/2/note', { note: 'late' })
    await vi.waitFor(() => {
      expect(calls.filter((call) => call.csrf === 'stale-token')).toHaveLength(2)
    })
    await first
    releaseLateResponse()
    await late

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(calls.filter((call) => call.csrf === 'fresh-token-1')).toHaveLength(2)
  })

  it('retries at most once when CSRF keeps failing', async () => {
    window.__csrfToken = 'stale-token'
    apiClient.defaults.adapter = async (config) => {
      calls.push({ url: config.url ?? '', method: config.method ?? '', csrf: readCsrf(config) })
      throwHttpError(config, 403, { detail: 'CSRF validation failed' })
    }

    const res = await apiClient.patch('/joblens/monitor_records/9/note', { note: 'again' })

    expect(res.data).toEqual({ status: '403', msg: 'CSRF validation failed', data: null })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(calls).toHaveLength(2)
  })

  it('does not refresh or retry ordinary 403 responses', async () => {
    window.__csrfToken = 'current-token'
    apiClient.defaults.adapter = async (config) => {
      calls.push({ url: config.url ?? '', method: config.method ?? '', csrf: readCsrf(config) })
      throwHttpError(config, 403, { detail: 'Admin privileges required' })
    }

    const res = await apiClient.patch('/joblens/monitor_records/7/archive', { archived: false })

    expect(res.data).toEqual({ status: '403', msg: 'Admin privileges required', data: null })
    expect(calls).toHaveLength(1)
    expect(fetchMock).not.toHaveBeenCalled()
  })
})
