/**
 * 响应契约 adapter（D6 迁移隔离层）。
 *
 * 把三种响应形态归一成消费者仍能读的旧 envelope `{status, msg, data}`：
 *   1. 旧 envelope（后端未迁移端点）——原样返回
 *   2. 新成功 {data, meta}（HTTP 2xx）——meta.code 映射回旧业务 status
 *   3. 新错误 {error:{code,message}}（HTTP 4xx/5xx）——http/code 映射回旧 status
 *
 * 命名铁律：httpStatus(数字) / legacyStatus(旧字符串码) / domainCode(新 meta.code)。
 * 破坏面隔离在此一处：后端逐端点切新格式时，消费者无需改动。
 */

/** 归一后的旧 envelope 形状（消费者读取的目标形状） */
export interface LegacyEnvelope {
  status: string
  msg: string
  data: unknown
}

/** 新 meta.code → 旧业务 status 映射（业务分支保 HTTP 200） */
const DOMAIN_CODE_TO_LEGACY: Record<string, string> = {
  NO_MONITOR_DATA: '404',
  DASHBOARD_NOT_FOUND: '404',
  STOP_BUT_RECORDED: 'J05',
  NO_RECORD_FOR_JOB: 'J06',
}

/** 新 error.code（HTTP 4xx/5xx）→ 旧 status 映射 */
const ERROR_CODE_TO_LEGACY: Record<string, string> = {
  JOB_NOT_EXIST: 'J01',
  JOB_ADD_ERROR: 'J02',
  FORBIDDEN: '403',
  BAD_REQUEST: '400',
  UNAUTHENTICATED: '401',
  UPSTREAM_ERROR: '500',
  INTERNAL_ERROR: '500',
}

/** HTTP 数字码 → 旧 status 兜底映射（error body 缺失时） */
function httpToLegacy(httpStatus: number): string {
  if (httpStatus === 401) return '401'
  if (httpStatus === 403) return '403'
  if (httpStatus === 400) return '400'
  if (httpStatus === 404) return 'J01'
  // 网关/依赖不可用保留原状态，避免被统一显示成泛化的「服务器错误」。
  if (httpStatus === 502 || httpStatus === 503 || httpStatus === 504) return String(httpStatus)
  return '500'
}

function isLegacyEnvelope(body: unknown): body is LegacyEnvelope {
  return (
    !!body &&
    typeof body === 'object' &&
    'status' in (body as Record<string, unknown>) &&
    typeof (body as Record<string, unknown>).status === 'string'
  )
}

/** 归一 HTTP 2xx 成功响应体 → 旧 envelope */
export function normalizeSuccess(body: unknown): LegacyEnvelope {
  // 1. 旧 envelope：原样
  if (isLegacyEnvelope(body)) {
    return {
      status: body.status,
      msg: typeof body.msg === 'string' ? body.msg : '',
      data: body.data ?? null,
    }
  }
  // 2. 新 {data, meta}
  if (body && typeof body === 'object') {
    const obj = body as Record<string, unknown>
    const meta = (obj.meta ?? {}) as Record<string, unknown>
    const domainCode = typeof meta.code === 'string' ? meta.code : undefined
    const legacyStatus = domainCode ? (DOMAIN_CODE_TO_LEGACY[domainCode] ?? '200') : '200'
    return {
      status: legacyStatus,
      msg: typeof obj.msg === 'string' ? obj.msg : '',
      data: 'data' in obj ? obj.data : null,
    }
  }
  // 3. 非对象：视为空数据成功
  return { status: '200', msg: '', data: body ?? null }
}

/** 归一 HTTP 4xx/5xx 错误响应 → 旧 envelope */
export function normalizeError(httpStatus: number, body: unknown): LegacyEnvelope {
  let domainCode: string | undefined
  let message = ''
  if (body && typeof body === 'object') {
    const detail = (body as Record<string, unknown>).detail
    if (typeof detail === 'string') message = detail
    const err = (body as Record<string, unknown>).error
    if (err && typeof err === 'object') {
      const e = err as Record<string, unknown>
      if (typeof e.code === 'string') domainCode = e.code
      if (typeof e.message === 'string') message = e.message
    }
  }
  const legacyStatus =
    (domainCode && ERROR_CODE_TO_LEGACY[domainCode]) || httpToLegacy(httpStatus)
  return { status: legacyStatus, msg: message, data: null }
}
