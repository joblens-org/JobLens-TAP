/**
 * 运行时配置 — 部署期取值（API 基址）由容器环境注入，同一镜像可在不同站点
 * 前缀/环境间复用，无需重新构建（见 nginx/render-runtime-config.sh）。
 *
 * 优先级：runtime-config.js 注入值 > 构建缺省（Vite base 推导的同源前缀）。
 * 构建缺省不再读取 VITE_API_BASE_URL，环境取值统一由部署仓提供。
 */

/** Vite 部署前缀（如 /joblens），与 vite.config.ts 的 base 一致。 */
const SITE_BASE = import.meta.env.BASE_URL.replace(/\/$/, '')

/** 缺省 API 基址：同源部署前缀下的 /api/v2（生产经前端 nginx 剥前缀反代）。 */
export const DEFAULT_API_BASE_URL = `${SITE_BASE}/api/v2`

/**
 * 校验运行时基址：只接受同源绝对路径，拒绝协议 URL、协议相对 URL、
 * 引号/反斜杠/空白/控制字符等异常输入，避免非法请求地址或注入。
 */
function normalizeApiBaseUrl(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined
  const trimmed = value.trim()
  if (trimmed.length === 0 || trimmed.length > 200) return undefined
  if (!trimmed.startsWith('/') || trimmed.startsWith('//')) return undefined
  if (!/^\/[A-Za-z0-9._~!$&()*+,;=:@%/-]+$/.test(trimmed)) return undefined
  return trimmed.replace(/\/+$/, '')
}

function readRuntimeApiBaseUrl(): unknown {
  const runtime: unknown = (globalThis as { __JOBLENS_RUNTIME_CONFIG__?: unknown })
    .__JOBLENS_RUNTIME_CONFIG__
  if (typeof runtime !== 'object' || runtime === null) return undefined
  return (runtime as { apiBaseUrl?: unknown }).apiBaseUrl
}

/** 读取 API 基址：运行时注入优先，否则回退缺省同源前缀。 */
export function getApiBaseUrl(): string {
  return normalizeApiBaseUrl(readRuntimeApiBaseUrl()) ?? DEFAULT_API_BASE_URL
}
