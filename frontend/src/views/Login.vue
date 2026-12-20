<template>
  <!--
    Login - 登录页
    SSO 单点登录流程（ticket 交换全部发生在服务端，前端不接触 ticket）:
      1. 已登录 → 直接跳转 next / /joblens
      2. 未登录 → 点击「登录 SSO」→ /auth/external/start?next={path}
         后端 302 到 SSO，认证成功后回调 /auth/external/callback 种 session cookie，
         再 302 回 next 页面
  -->
  <div class="login-page">
    <div class="login-container">
      <el-card class="login-card" shadow="always">
        <!-- 品牌标识 -->
        <div class="login-brand">
          <h1 class="brand-name">JobLens</h1>
          <p class="brand-desc">Job Monitoring Platform</p>
        </div>

        <!-- 登录表单 -->
        <div class="login-form">
          <!-- 检查登录状态中 -->
          <div v-if="isChecking" class="exchange-status">
            <el-icon :size="32" class="is-loading">
              <Loading />
            </el-icon>
            <p class="exchange-text">Checking login status...</p>
          </div>

          <!-- passwd 模式：用户名密码表单（分发密码可只填密码） -->
          <template v-else-if="authMode === 'passwd'">
            <el-form class="passwd-form" @submit.prevent="handlePasswdLogin">
              <el-input
                v-model="username"
                placeholder="Username (optional for access codes)"
                size="large"
                autocomplete="username"
                clearable
              />
              <el-input
                v-model="password"
                type="password"
                placeholder="Password"
                size="large"
                autocomplete="current-password"
                show-password
              />
              <p v-if="loginError" class="login-error">{{ loginError }}</p>
              <el-button
                type="primary"
                size="large"
                class="sso-btn"
                :loading="isSubmitting"
                native-type="submit"
              >
                {{ isSubmitting ? 'Signing in...' : 'Sign In' }}
              </el-button>
            </el-form>
          </template>

          <!-- oidc 模式：跳转 OIDC provider -->
          <template v-else-if="authMode === 'oidc'">
            <el-button
              type="primary"
              size="large"
              class="sso-btn"
              :loading="isRedirecting"
              @click="handleOidcLogin"
            >
              {{ isRedirecting ? 'Redirecting...' : 'OIDC Login' }}
            </el-button>
          </template>

          <!-- external_ticket / legacy_compat：SSO 登录按钮 -->
          <template v-else>
            <el-button
              type="primary"
              size="large"
              class="sso-btn"
              :loading="isRedirecting"
              @click="handleSSOLogin"
            >
              {{ isRedirecting ? 'Redirecting...' : 'SSO Login' }}
            </el-button>
          </template>
        </div>
      </el-card>

      <!-- 页脚版权 -->
      <p class="login-footer">
        &copy; {{ currentYear }} JobLens. All rights reserved.
      </p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, onMounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Loading } from '@element-plus/icons-vue'
import { getAuthMode, startLogin, startOidcLogin, passwdLogin } from '@/api/auth'
import type { AuthMode } from '@/api/auth'
import { useAuth } from '@/composables/useAuth'

// ---- 依赖注入 ----
const route = useRoute()
const router = useRouter()
const { checkAuth } = useAuth()

// ---- 响应式状态 ----
const isChecking = ref(true)
const isRedirecting = ref(false)
const isSubmitting = ref(false)
const authMode = ref<AuthMode | null>(null)
const username = ref('')
const password = ref('')
const loginError = ref<string | null>(null)

// ---- 计算属性 ----
const currentYear = new Date().getFullYear()

/** 登录成功后的回跳路径（优先取 query 里的 next） */
function resolveNextPath(): string {
  const next = route.query.next as string | undefined
  return next && next.startsWith('/') ? next : '/joblens'
}

/** 处理 SSO 登录 - 交给后端 /auth/external/start 发起外部认证 */
function handleSSOLogin() {
  isRedirecting.value = true
  startLogin(resolveNextPath())
}

/** 处理 OIDC 登录 - 交给后端 /auth/oidc/login 发起 authorization code + PKCE */
function handleOidcLogin() {
  isRedirecting.value = true
  startOidcLogin(resolveNextPath())
}

/** 处理密码登录（passwd 模式，含管理员账号与分发密码） */
async function handlePasswdLogin() {
  if (!password.value) {
    loginError.value = 'Please enter your password'
    return
  }
  isSubmitting.value = true
  loginError.value = null
  try {
    await passwdLogin(username.value.trim(), password.value)
    router.replace(resolveNextPath())
  } catch (err) {
    loginError.value = err instanceof Error ? err.message : 'Login failed'
  } finally {
    isSubmitting.value = false
  }
}

// ---- 生命周期 ----
onMounted(async () => {
  try {
    authMode.value = await getAuthMode()
  } catch {
    authMode.value = null
  }
  try {
    // 已有有效 session → 直接进入，不再要求用户点按钮
    const authed = await checkAuth()
    if (authed) {
      router.replace(resolveNextPath())
      return
    }
  } catch {
    // 检查失败视为未登录，继续展示登录按钮
  }
  isChecking.value = false
})
</script>

<style scoped>
/* ---- 页面容器 ----
   全屏居中，渐变背景 */
.login-page {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 100vh;
  background: linear-gradient(135deg, #f5f7fa 0%, #e4e7ed 100%);
}

.login-container {
  width: 100%;
  max-width: 400px;
  padding: var(--spacing-lg);
}

/* ---- 卡片 ----
   圆角阴影，内边距宽松 */
.login-card {
  border-radius: var(--border-radius-lg);
  border: none;
}

.login-card :deep(.el-card__body) {
  padding: var(--spacing-xl);
}

/* ---- 品牌标识 ----
   居中，JobLens 品牌色 */
.login-brand {
  text-align: center;
  margin-bottom: var(--spacing-xl);
}

.brand-name {
  font-size: 28px;
  font-weight: 700;
  color: var(--primary-color);
  margin: 0 0 var(--spacing-xs) 0;
  letter-spacing: 1px;
}

.brand-desc {
  font-size: var(--font-size-md);
  color: var(--text-color-secondary);
  margin: 0;
}

/* ---- 登录表单 ----
   垂直居中布局 */
.login-form {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--spacing-md);
}

.passwd-form {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: var(--spacing-sm);
}

.login-error {
  margin: 0;
  font-size: var(--font-size-sm);
  color: var(--el-color-danger, #f56c6c);
  text-align: center;
}

.sso-btn {
  width: 100%;
  height: 44px;
  font-size: var(--font-size-lg);
  border-radius: var(--border-radius-sm);
}

/* ---- 验证中状态 ----
   居中，加载图标 + 文字 */
.exchange-status {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--spacing-sm);
  padding: var(--spacing-md) 0;
}

.exchange-text {
  font-size: var(--font-size-md);
  color: var(--text-color-secondary);
  margin: 0;
}

/* ---- 错误提示 ----
   红色文字，居中 */
.error-msg {
  font-size: var(--font-size-sm);
  color: var(--color-danger);
  text-align: center;
  margin: 0;
}

/* ---- 页脚 ----
   居中，灰色文字 */
.login-footer {
  text-align: center;
  font-size: var(--font-size-xs);
  color: var(--text-color-placeholder);
  margin-top: var(--spacing-lg);
}
</style>
