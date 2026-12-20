import { describe, it, expect } from 'vitest'
import { normalizeSuccess, normalizeError } from '@/api/adapter'

// normalizeSuccess：HTTP 2xx 响应体（旧 envelope 或 新 {data,meta}）→ 旧 {status,msg,data}
describe('normalizeSuccess', () => {
  it('passes through legacy envelope unchanged', () => {
    const body = { status: '200', msg: 'ok', data: [1, 2] }
    expect(normalizeSuccess(body)).toEqual({ status: '200', msg: 'ok', data: [1, 2] })
  })

  it('legacy business status preserved (J05)', () => {
    const body = { status: 'J05', msg: 'stopped', data: { jobId: '1.0' } }
    expect(normalizeSuccess(body)).toEqual({ status: 'J05', msg: 'stopped', data: { jobId: '1.0' } })
  })

  it('new {data,meta} success → status 200', () => {
    const body = { data: [1, 2], meta: {} }
    const out = normalizeSuccess(body)
    expect(out.status).toBe('200')
    expect(out.data).toEqual([1, 2])
  })

  it('new meta.code NO_MONITOR_DATA → legacy 404 (keep collect branch)', () => {
    const body = { data: null, meta: { code: 'NO_MONITOR_DATA' } }
    expect(normalizeSuccess(body).status).toBe('404')
  })

  it('new meta.code STOP_BUT_RECORDED → legacy J05', () => {
    const body = { data: { jobId: '1.0' }, meta: { code: 'STOP_BUT_RECORDED' } }
    const out = normalizeSuccess(body)
    expect(out.status).toBe('J05')
    expect(out.data).toEqual({ jobId: '1.0' })
  })

  it('new meta.code NO_RECORD_FOR_JOB → legacy J06', () => {
    expect(normalizeSuccess({ data: null, meta: { code: 'NO_RECORD_FOR_JOB' } }).status).toBe('J06')
  })

  it('new meta.code DASHBOARD_NOT_FOUND → legacy 404', () => {
    expect(normalizeSuccess({ data: null, meta: { code: 'DASHBOARD_NOT_FOUND' } }).status).toBe('404')
  })
})

// normalizeError：HTTP 4xx/5xx 错误体 {error:{code,message}} → 旧 {status,msg,data}
describe('normalizeError', () => {
  it('preserves admin API detail errors so rejected batch previews explain their failure', () => {
    expect(normalizeError(409, { detail: '当前选择已失效' }).msg).toBe('当前选择已失效')
  })
  it('JOB_NOT_EXIST (http 404) → legacy J01', () => {
    const out = normalizeError(404, { error: { code: 'JOB_NOT_EXIST', message: 'gone' } })
    expect(out.status).toBe('J01')
    expect(out.msg).toBe('gone')
  })

  it('FORBIDDEN (http 403) → legacy 403', () => {
    expect(normalizeError(403, { error: { code: 'FORBIDDEN', message: 'no' } }).status).toBe('403')
  })

  it('BAD_REQUEST (http 400) → legacy 400', () => {
    expect(normalizeError(400, { error: { code: 'BAD_REQUEST', message: 'bad' } }).status).toBe('400')
  })

  it('upstream/system (http 502) → legacy 500', () => {
    expect(normalizeError(502, { error: { code: 'UPSTREAM_ERROR', message: 'tap down' } }).status).toBe('500')
  })

  it('http status without error body → legacy status from http code', () => {
    expect(normalizeError(500, null).status).toBe('500')
  })

  it('preserves 503 unready so the UI can show a service-unavailable message', () => {
    const out = normalizeError(503, { status: 'unready' })
    expect(out.status).toBe('503')
    expect(out.msg).toBe('')
    expect(out.data).toBeNull()
  })

  it('preserves 502/504 gateway statuses instead of collapsing them into 500', () => {
    expect(normalizeError(502, null).status).toBe('502')
    expect(normalizeError(504, null).status).toBe('504')
  })
})
