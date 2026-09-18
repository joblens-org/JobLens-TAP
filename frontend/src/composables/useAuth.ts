/**
 * useAuth() — 认证状态管理 composable
 *
 * 使用全局共享状态（单例模式），多个组件调用 useAuth() 共享同一份状态。
 * 不使用 Vuex 或 Pinia。
 *
 * 使用方式:
 *   const { user, isAdmin, isAuthenticated, login, logout, initialize } = useAuth()
 *
 * 参考: .omo/evidence/task-19-unauth-redirect.txt
 */

import { ref, computed, readonly } from 'vue'
import {
  getAuthMode,
  getCurrentUser,
  startLogin,
  logout as logoutApi,
  getCsrfToken,
  clearAuthCache,
} from '@/api/auth'
import type { UserIdentity, AuthMode } from '@/api/auth'

// ============================================================
// 全局共享状态（模块级单例）
// ============================================================

/** 当前登录用户信息 */
const user = ref<UserIdentity | null>(null)

/** 当前认证模式 */
const authMode = ref<AuthMode | null>(null)

/** 认证状态加载中 */
const loading = ref(false)

/** 认证错误信息 */
const error = ref<string | null>(null)

// ============================================================
// useAuth() composable
// ============================================================

/**
 * 返回认证状态和方法
 *
 * 状态为只读响应式引用，确保状态只能通过暴露的方法修改。
 */
export function useAuth() {
  // ── 计算属性 ──

  /** 是否已认证 */
  const isAuthenticated = computed<boolean>(() => user.value !== null)

  /** 是否为管理员 */
  const isAdmin = computed<boolean>(() => user.value?.is_admin ?? false)

  /** 当前用户权限列表 */
  const permissions = computed<string[]>(() => user.value?.permissions ?? [])

  /** 当前用户组列表 */
  const groups = computed<string[]>(() => user.value?.groups ?? [])

  /** 当前用户名 */
  const username = computed<string>(() => user.value?.username ?? '')

  // ── 方法 ──

  /**
   * 初始化认证状态
   *
   * 调用时机: App.vue onMounted 或 router beforeEach
   *
   * 流程:
   *   1. 获取认证模式 → /auth/mode
   *   2. 获取当前用户 → /auth/me
   *   3. 如果是 external_ticket/legacy_compat 模式，初始化 CSRF token
   */
  async function initialize(): Promise<void> {
    loading.value = true
    error.value = null

    try {
      // 1. 获取认证模式
      authMode.value = await getAuthMode()

      // 2. 获取当前用户
      user.value = await getCurrentUser()

      // 3. 如果是 external_ticket 或 legacy_compat 模式，初始化 CSRF token
      if (authMode.value === 'external_ticket' || authMode.value === 'legacy_compat') {
        try {
          const token = await getCsrfToken()
          window.__csrfToken = token
        } catch {
          // CSRF 初始化失败不阻塞应用启动
          console.warn('[Auth] CSRF token initialization failed, state-changing requests may be rejected')
        }
      }
    } catch (err) {
      error.value = err instanceof Error ? err.message : 'Auth initialization failed'
      user.value = null
      throw err
    } finally {
      loading.value = false
    }
  }

  /**
   * 启动登录流程
   *
   * 重定向浏览器到 /auth/external/start?next={currentPath}
   */
  function login(nextPath?: string): void {
    startLogin(nextPath)
  }

  /**
   * 登出
   *
   * 调用后端 /auth/logout 清除 session，
   * 然后清除前端状态并重定向到首页。
   */
  async function logoutUser(): Promise<void> {
    try {
      await logoutApi()
    } catch {
      // 登出 API 失败不影响前端状态清除
      console.warn('[Auth] Logout API call failed, clearing local state anyway')
    } finally {
      // 无论后端请求是否成功，清除前端状态
      user.value = null
      authMode.value = null
      clearAuthCache()
      window.location.href = import.meta.env.BASE_URL
    }
  }

  /**
   * 刷新用户信息（不重新获取 auth mode）
   *
   * 调用时机: 用户信息可能变更时（如权限变更）
   */
  async function refreshUser(): Promise<void> {
    try {
      user.value = await getCurrentUser()
    } catch (err) {
      // 刷新失败 → 可能 session 已过期
      user.value = null
      throw err
    }
  }

  /**
   * 检查认证状态
   *
   * 静默检查当前 session 是否有效。
   * 与 initialize() 不同，此方法不修改 authMode 且不抛出异常。
   *
   * @returns 是否已认证
   */
  async function checkAuth(): Promise<boolean> {
    try {
      user.value = await getCurrentUser()
      return true
    } catch {
      user.value = null
      return false
    }
  }

  // ── 注册全局事件监听 ──

  // 监听 401 拦截器触发的 auth:unauthorized 事件
  // 当任何 API 请求返回 401 时，自动清除用户状态
  if (typeof window !== 'undefined') {
    window.addEventListener('auth:unauthorized', () => {
      user.value = null
      window.__csrfToken = null
    })
  }

  // ── 返回 ──

  return {
    // 状态（只读）
    user: readonly(user),
    authMode: readonly(authMode),
    isAuthenticated,
    isAdmin,
    permissions,
    groups,
    username,
    loading: readonly(loading),
    error: readonly(error),

    // 方法
    initialize,
    login,
    logout: logoutUser,
    refresh: refreshUser,
    checkAuth,
  }
}
