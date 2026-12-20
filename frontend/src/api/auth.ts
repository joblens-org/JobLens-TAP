/**
 * 认证模块 — 认证工具函数
 *
 * 设计原则:
 *   1. 所有请求使用 HttpOnly session cookie 认证
 *   2. 不使用 localStorage/sessionStorage 存储凭证
 *   3. 旧版 Bearer token 模式完全移除
 *   4. 旧版 /system/user/credential 端点不再调用
 *
 * 参考: .omo/evidence/task-19-unauth-redirect.txt
 */

// ============================================================
// TypeScript 接口定义
// ============================================================

/** 用户身份信息（与后端 UserIdentity 对应） */
export interface UserIdentity {
  username: string
  /** 权限列表: ["cpu", "AlmaLinux9", "joblens:admin", ...] */
  permissions: string[]
  /** 计算组列表: ["lhaaso", "juno", ...] */
  groups: string[]
  /** 身份标签: ["admin", "user"] 或 ["user"] */
  identity: string[]
  /** 是否管理员 */
  is_admin: boolean
}

/** 认证状态（前端使用） */
export interface AuthState {
  user: UserIdentity | null
  isAuthenticated: boolean
  isAdmin: boolean
  authMode: AuthMode | null
  loading: boolean
  error: string | null
}

/** 认证模式 */
export type AuthMode = 'dev' | 'external_ticket' | 'legacy_compat' | 'oidc' | 'passwd'

/** /auth/mode 响应 */
interface AuthModeResponse {
  auth_mode: AuthMode
}

/** /auth/csrf 响应 */
interface CsrfTokenResponse {
  csrf_token: string
}

// ============================================================
// 模块级缓存
// ============================================================

/** 缓存的认证模式（内存，不存 localStorage） */
let cachedAuthMode: AuthMode | null = null

// 站点部署前缀（Vite base，如 /joblens）。auth 端点经前端 nginx 在同前缀下反代到后端，
// 故所有 /auth/* 请求必须带此前缀，否则会打到 inkfront 根路径而非 joblens 后端。
const SITE_BASE = import.meta.env.BASE_URL.replace(/\/$/, '')

// ============================================================
// 核心函数
// ============================================================

/**
 * 获取当前后端认证模式
 *
 * 端点: GET /auth/mode
 * 认证: 不需要
 * 返回: 'dev' | 'external_ticket' | 'legacy_compat'
 *
 * 调用时机:
 *   - 应用初始化时调用一次
 *   - 结果缓存到内存（不存 localStorage）
 *   - 用于决定认证流程分支
 */
export async function getAuthMode(): Promise<AuthMode> {
  // 返回缓存值，避免重复请求
  if (cachedAuthMode !== null) {
    return cachedAuthMode
  }

  const response = await fetch(`${SITE_BASE}/auth/mode`, {
    credentials: 'include'
  })

  if (!response.ok) {
    throw new Error(`Failed to get auth mode: ${response.status}`)
  }

  const data: AuthModeResponse = await response.json()
  cachedAuthMode = data.auth_mode
  return data.auth_mode
}

/**
 * 获取当前登录用户信息
 *
 * 端点: GET /auth/me
 * 认证: 需要有效 session cookie
 *
 * 成功响应 (HTTP 200):
 *   {
 *     "username": "zhangsan",
 *     "permissions": ["cpu", "AlmaLinux9", "joblens:admin"],
 *     "groups": ["lhaaso", "juno"],
 *     "identity": ["admin", "user"],
 *     "is_admin": true
 *   }
 *
 * 失败响应 (HTTP 401):
 *   {"error": "unauthorized", "detail": "No valid session"}
 *
 * 调用时机:
 *   - 应用初始化时调用
 *   - 页面刷新后调用
 *   - 路由守卫中调用
 *   - dev 模式下始终返回固定 dev-user
 */
export async function getCurrentUser(): Promise<UserIdentity> {
  const response = await fetch(`${SITE_BASE}/auth/me`, {
    credentials: 'include'
  })

  if (!response.ok) {
    throw new Error(`Failed to get user info: ${response.status}`)
  }

  return response.json()
}

/**
 * 触发登录流程
 *
 * 行为: 重定向浏览器到 /auth/external/start
 *
 * 调用时机:
 *   - 应用初始化时检测到未登录
 *   - 路由守卫检测到未认证
 *   - 用户主动点击"登录"按钮
 *   - 401 拦截器触发
 *
 * 注意: 此函数使用 window.location.href 进行全页面重定向，
 *       不是 Vue Router 导航。因为登录流程需要完整页面跳转到
 *       外部 Provider（302 重定向链）。
 *
 * 注意: dev 模式下此函数不应被调用（dev 模式不需要登录）。
 *       如果被调用，API 会返回 501 Not Implemented。
 *
 * @param nextPath - 登录成功后回跳的路径，默认使用当前页面路径
 */
export function startLogin(nextPath?: string): void {
  const targetPath = nextPath || window.location.pathname + window.location.search
  const loginUrl = `${SITE_BASE}/auth/external/start?next=${encodeURIComponent(targetPath)}`
  window.location.href = loginUrl
}

/**
 * 跳转 OIDC 登录（oidc 模式）
 *
 * 端点: GET /auth/oidc/login（后端生成 state/nonce/PKCE 后 302 到 issuer）
 */
export function startOidcLogin(nextPath?: string): void {
  const targetPath = nextPath || window.location.pathname + window.location.search
  const loginUrl = `${SITE_BASE}/auth/oidc/login?next=${encodeURIComponent(targetPath)}`
  window.location.href = loginUrl
}

/**
 * 用户名密码登录（passwd 模式）
 *
 * 端点: POST /auth/passwd/login
 * 认证: 无需 session（登录前无 session，后端以 Origin 头防跨站）
 * 返回: 登录用户身份；失败时抛 Error（detail 为后端错误信息）
 */
export async function passwdLogin(username: string, password: string): Promise<UserIdentity> {
  const response = await fetch(`${SITE_BASE}/auth/passwd/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    credentials: 'include',
    body: JSON.stringify({ username, password })
  })
  if (!response.ok) {
    const detail = await response.json().catch(() => ({ detail: 'Login failed' }))
    throw new Error((detail as { detail?: string }).detail ?? 'Login failed')
  }
  const data = (await response.json()) as { user: UserIdentity }
  return data.user
}

/**
 * 登出当前用户
 *
 * 端点: POST /auth/logout
 * 认证: 需要有效 session cookie + CSRF token（external_ticket 模式）
 *
 * 响应: HTTP 200, {"status": "logged_out"}
 *       同时 Set-Cookie: __Host-joblens_session=; Max-Age=0
 *
 * 调用时机:
 *   - 用户点击"登出"按钮
 *   - 前端主动清除会话
 *
 * 注意: 登出后前端应清除本地用户状态并重定向到首页。
 *       后端已清除 session，前端选择重定向目标:
 *         - dev 模式: 重定向到 /joblens（直接重新获取 dev-user）
 *         - 其他模式: 重定向到 /（首页，触发登录流程）
 */
export async function logout(): Promise<void> {
  const csrfToken = getCsrfTokenSync()
  const headers: Record<string, string> = {
    'Content-Type': 'application/json'
  }

  if (csrfToken) {
    headers['X-CSRF-Token'] = csrfToken
  }

  const response = await fetch(`${SITE_BASE}/auth/logout`, {
    method: 'POST',
    headers,
    credentials: 'include'
  })

  // 401 表示 session 已失效，仍然视为登出成功
  if (!response.ok && response.status !== 401) {
    throw new Error(`Logout failed: ${response.status}`)
  }
}

/**
 * 获取 CSRF Token
 *
 * 端点: GET /auth/csrf
 * 认证: 需要有效 session cookie
 *
 * 响应 (HTTP 200):
 *   {"csrf_token": "abc123..."}
 *
 * 同时后端设置 Set-Cookie: __Host-joblens_csrf=<token>; HttpOnly; ...
 *
 * 前端行为:
 *   1. 调用此函数获取 token 明文
 *   2. 将 token 存入内存变量（不存 localStorage）
 *   3. 在 state-changing 请求中设置 X-CSRF-Token 头
 *
 * 调用时机:
 *   - 应用初始化时（登录成功后）
 *   - 收到 403 CSRF 错误时由 API 拦截器自动刷新并重试一次
 *
 * 注意: dev 模式下此端点返回 501，前端应跳过 CSRF 初始化。
 */
export async function getCsrfToken(): Promise<string> {
  const response = await fetch(`${SITE_BASE}/auth/csrf`, {
    credentials: 'include'
  })

  if (!response.ok) {
    throw new Error(`Failed to get CSRF token: ${response.status}`)
  }

  const data: CsrfTokenResponse = await response.json()
  // 后端每次 GET /auth/csrf 都会轮换 token，必须同步更新内存，
  // 否则其他页面/标签轮换后，本页写请求仍会带上旧 token 触发 CSRF 403。
  window.__csrfToken = data.csrf_token
  return data.csrf_token
}

/**
 * 同步获取内存中的 CSRF Token
 *
 * 用于请求拦截器，在 state-changing 请求中注入 X-CSRF-Token 头。
 * 返回 null 表示 CSRF 未启用或未初始化。
 */
export function getCsrfTokenSync(): string | null {
  return window.__csrfToken || null
}

/**
 * 清除认证缓存（用于测试或强制重新获取）
 */
export function clearAuthCache(): void {
  cachedAuthMode = null
  window.__csrfToken = null
}
