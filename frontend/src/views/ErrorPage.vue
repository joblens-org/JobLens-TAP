<template>
  <!--
    ErrorPage - 错误展示页
    支持 404（页面不存在）、401（未授权）等错误码
    使用 Element Plus el-result 组件
  -->
  <div class="error-page">
    <el-result
      :icon="resultIcon"
      :title="displayTitle"
      :sub-title="displayMessage"
    >
      <template #extra>
        <el-button type="primary" size="large" @click="handleBack">
          {{ backText }}
        </el-button>
      </template>
    </el-result>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useRouter } from 'vue-router'

// ---- Props 定义 ----
const props = withDefaults(defineProps<{
  errorCode?: number
  errorMessage?: string
}>(), {
  errorCode: 500,
  errorMessage: ''
})

// ---- 依赖注入 ----
const router = useRouter()

// ---- 错误码映射 ----
const errorConfig = computed(() => {
  const configs: Record<number, { icon: string; title: string; message: string; backText: string }> = {
    400: {
      icon: 'warning',
      title: '400',
      message: 'Bad request. The request could not be understood by the server.',
      backText: 'Back to JobLens'
    },
    401: {
      icon: 'error',
      title: '401',
      message: 'You are not authorized. Please log in first.',
      backText: 'Back to Login'
    },
    403: {
      icon: 'error',
      title: '403',
      message: 'You do not have permission for this operation.',
      backText: 'Back to JobLens'
    },
    404: {
      icon: 'warning',
      title: '404',
      message: 'The page you visited does not exist.',
      backText: 'Back to JobLens'
    },
    422: {
      icon: 'warning',
      title: '422',
      message: 'Some request fields are invalid. Please check your input.',
      backText: 'Back to JobLens'
    },
    500: {
      icon: 'error',
      title: '500',
      message: 'The server encountered an error. Please try again later.',
      backText: 'Back to JobLens'
    },
    501: {
      icon: 'warning',
      title: '501',
      message: 'This feature is not available in the current authentication mode.',
      backText: 'Back to JobLens'
    },
    502: {
      icon: 'error',
      title: '502',
      message: 'The upstream service is temporarily unavailable. Please try again later.',
      backText: 'Back to JobLens'
    },
    503: {
      icon: 'warning',
      title: '503',
      message: 'The service is temporarily unavailable. Please try again later.',
      backText: 'Back to JobLens'
    },
    504: {
      icon: 'warning',
      title: '504',
      message: 'The server took too long to respond. Please try again.',
      backText: 'Back to JobLens'
    }
  }

  return configs[props.errorCode] || configs[500]
})

// ---- 计算属性 ----
const resultIcon = computed(() => errorConfig.value.icon as 'error' | 'warning' | 'info' | 'success')
const displayTitle = computed(() => errorConfig.value.title)
const displayMessage = computed(() => props.errorMessage || errorConfig.value.message)
const backText = computed(() => errorConfig.value.backText)

// ---- 事件处理 ----
function handleBack() {
  if (props.errorCode === 401) {
    router.replace('/login')
  } else {
    router.replace('/joblens')
  }
}
</script>

<style scoped>
/* ---- 页面容器 ----
   全屏居中，背景与全局一致 */
.error-page {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 100vh;
  background: var(--bg-color);
  padding: var(--spacing-xl);
}

/* ---- el-result 样式覆盖 ----
   加大标题字号，增强视觉冲击力 */
.error-page :deep(.el-result__title) {
  font-size: 72px;
  font-weight: 700;
  color: var(--primary-color);
  line-height: 1;
}

.error-page :deep(.el-result__subtitle) {
  font-size: var(--font-size-lg);
  color: var(--text-color-secondary);
  margin-top: var(--spacing-sm);
}

.error-page :deep(.el-result__icon) {
  margin-bottom: var(--spacing-md);
}

.error-page :deep(.el-result__extra) {
  margin-top: var(--spacing-xl);
}
</style>