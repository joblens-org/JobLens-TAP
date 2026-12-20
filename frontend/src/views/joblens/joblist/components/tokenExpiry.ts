/**
 * tokenExpiry — Agent token 到期视图（纯函数）。
 *
 * AgentApiDialog 的到期展示从原始 ISO 串改为「本地绝对时间 + 相对描述」，
 * 并在临期（≤ TOKEN_EXPIRY_WARNING_DAYS 天）时给出警示，缓解长周期 agent
 * 会话因 token 静默过期而中断（410）的痛点。
 */
import { formatServerTimeLocal } from '@/domain/datetime'
import { parseServerTime } from '@/domain/datetime'

/** 临期警示阈值（天） */
export const TOKEN_EXPIRY_WARNING_DAYS = 7

const MS_PER_DAY = 86_400_000

export interface TokenExpiryView {
  /** 组合好的展示文案：`本地时间 (相对描述)` */
  label: string
  /** 剩余整天数（不足一天为 0） */
  daysLeft: number
  /** 剩余 ≤ 7 天（未过期） */
  expiring: boolean
  /** 已过期或时间无法解析 */
  expired: boolean
}

export function tokenExpiry(expiresAt: string, now: Date): TokenExpiryView {
  const expires = parseServerTime(expiresAt)
  if (!expires) {
    return { label: `${expiresAt || '-'} (unknown expiry)`, daysLeft: 0, expiring: false, expired: true }
  }
  const diff = expires.getTime() - now.getTime()
  if (diff <= 0) {
    return { label: `${formatServerTimeLocal(expiresAt)} (expired)`, daysLeft: 0, expiring: false, expired: true }
  }
  const daysLeft = Math.floor(diff / MS_PER_DAY)
  const relative =
    daysLeft >= 1 ? `in ${daysLeft} day${daysLeft === 1 ? '' : 's'}` : 'expires in <1 day'
  return {
    label: `${formatServerTimeLocal(expiresAt)} (${relative})`,
    daysLeft,
    expiring: daysLeft <= TOKEN_EXPIRY_WARNING_DAYS,
    expired: false,
  }
}
