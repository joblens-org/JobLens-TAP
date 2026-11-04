/**
 * 时区/时间格式化纯函数（无 Vue 依赖，可单测）。
 * 从 detail/index.vue 抽出，供监控数据时间窗处理复用。
 */

/** 获取指定日期的本地时区偏移，历史日期须使用当天的夏令时规则。 */
export function getTzSuffix(date: Date = new Date()): string {
  const offset = -date.getTimezoneOffset()
  const pad = (n: number) => String(Math.floor(n)).padStart(2, '0')
  const sign = offset >= 0 ? '+' : '-'
  return sign + pad(Math.abs(offset) / 60) + ':' + pad(Math.abs(offset) % 60)
}

/** 将 Date 转为带时区的 ISO 字符串 */
export function toISOWithTZ(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}${getTzSuffix(date)}`
}

export function hasTimezoneSuffix(value: string): boolean {
  return /(?:Z|[+-]\d{2}:?\d{2})$/.test(value)
}

/** 后端时间统一使用的时区（Asia/Shanghai，UTC+8，无夏令时） */
const SERVER_UTC_OFFSET = '+08:00'

/**
 * 解析后端返回的时间字符串为 Date。
 * 支持：
 *  - 已带时区（Z / ±HH:MM / ±HHMM）→ 原生解析
 *  - 规范裸时间 "YYYY-MM-DD HH:mm:ss" / "YYYY-MM-DDTHH:mm:ss" → 视为 +08:00
 *  - 历史监视记录格式 "MM-DD-YYYY, HH:mm:ss" → 视为 +08:00
 * 无法识别返回 null。
 */
export function parseServerTime(value: string | null | undefined): Date | null {
  if (!value) return null
  const text = String(value).trim()
  if (!text) return null
  const legacy = text.match(/^(\d{2})-(\d{2})-(\d{4}), (\d{2}:\d{2}:\d{2})$/)
  if (legacy) {
    const [, mm, dd, yyyy, hms] = legacy
    return toValidDate(`${yyyy}-${mm}-${dd}T${hms}${SERVER_UTC_OFFSET}`)
  }
  const normalized = text.includes('T') ? text : text.replace(' ', 'T')
  if (hasTimezoneSuffix(normalized)) return toValidDate(normalized)
  return toValidDate(`${normalized}${SERVER_UTC_OFFSET}`)
}

function toValidDate(iso: string): Date | null {
  const d = new Date(iso)
  return isNaN(d.getTime()) ? null : d
}

/**
 * 将后端时间字符串转换为浏览器本地时区的展示文本。
 * 空值返回 "-"；无法解析则原样返回，避免历史/脏数据丢失。
 */
export function formatServerTimeLocal(
  value: string | null | undefined,
  format: 'full' | 'date' | 'time' = 'full',
): string {
  if (!value) return '-'
  const date = parseServerTime(value)
  if (!date) return String(value)
  const pad = (n: number) => String(n).padStart(2, '0')
  const y = date.getFullYear()
  const mo = pad(date.getMonth() + 1)
  const day = pad(date.getDate())
  const h = pad(date.getHours())
  const mi = pad(date.getMinutes())
  const s = pad(date.getSeconds())
  if (format === 'date') return `${y}-${mo}-${day}`
  if (format === 'time') return `${h}:${mi}:${s}`
  return `${y}-${mo}-${day} ${h}:${mi}:${s}`
}

/**
 * 时长文案（与 utils/format calculateDuration 同风格："1d2h3m4s"）。
 * 起点缺失/无法解析 → '—'；时钟偏移（起点在未来）→ 钳制为 0s。
 * overview jobsTableRows 与 joblist 运行时长列共用此纯函数。
 */
export function formatDurationSince(startIso: string | null | undefined, now: Date): string {
  const start = parseServerTime(startIso)
  if (!start) return '—'
  const diffSeconds = Math.max(0, Math.floor((now.getTime() - start.getTime()) / 1000))
  if (diffSeconds < 60) return `${diffSeconds}s`
  if (diffSeconds < 3600) return `${Math.floor(diffSeconds / 60)}m${diffSeconds % 60}s`
  if (diffSeconds < 86400) {
    return `${Math.floor(diffSeconds / 3600)}h${Math.floor((diffSeconds % 3600) / 60)}m${diffSeconds % 60}s`
  }
  return `${Math.floor(diffSeconds / 86400)}d${Math.floor((diffSeconds % 86400) / 3600)}h${Math.floor((diffSeconds % 3600) / 60)}m${diffSeconds % 60}s`
}

/**
 * 时序 x 轴短标签（浏览器本地时区）：非零点 HH:mm，本地零点 MM-DD HH:mm
 * （跨日窗口给日期上下文）。≤14 字符、无 'T'；x 轴原始 timestamp 数据/时区不变，
 * 仅展示层转换。无法解析原样返回（脏数据不丢失）。供 LinePanel（detail/overview 共用）。
 */
export function formatShortAxisTime(value: string): string {
  const date = parseServerTime(value)
  if (!date) return value
  const pad = (n: number) => String(n).padStart(2, '0')
  const hh = pad(date.getHours())
  const mi = pad(date.getMinutes())
  if (date.getHours() === 0 && date.getMinutes() === 0) {
    return `${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${hh}:${mi}`
  }
  return `${hh}:${mi}`
}

export function withTimezone(value: string): string {
  if (hasTimezoneSuffix(value)) return value
  const normalized = value.includes('T') ? value : value.replace(' ', 'T')
  const date = toValidDate(normalized)
  return date ? toISOWithTZ(date) : value
}

/** 本地时间输入转为带偏移的 ISO；服务器返回值须使用 parseServerTime。 */
export function localTextToIso(value: string | null | undefined): string | null {
  if (!value) return null
  return withTimezone(value.includes('T') ? value : value.replace(' ', 'T'))
}

/** 获取默认时间范围（当前时间前1小时） */
export function getDefaultTimeRange(): [string, string] {
  const end = new Date()
  const start = new Date()
  start.setTime(start.getTime() - 3600 * 1000)
  return [toISOWithTZ(start), toISOWithTZ(end)]
}

/** 标准化时间戳：ISO → "YYYY-MM-DD HH:mm:ss" */
export function normalizeTs(ts: string | null): string {
  if (!ts) return ''
  const text = String(ts)
  const idx = text.indexOf('T')
  if (idx === -1) return text
  const datePart = text.substring(0, idx)
  const timePart = text.substring(idx + 1).split(/[-+]/)[0].split('.')[0]
  return datePart + ' ' + timePart
}
