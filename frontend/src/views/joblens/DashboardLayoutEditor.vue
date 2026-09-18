<!--
  DashboardLayoutEditor - 独立布局编辑页
  全局共享配置 uid = 'job-detail-default' 的多标签看板布局编辑。
  从 AppHeader 右上角下拉菜单进入(仅 admin 可见入口),后端 PUT 有 admin 校验兜底。
-->
<template>
  <div
    class="layout-editor-container"
    v-loading="loading"
    element-loading-text="Loading layout config..."
    element-loading-background="rgba(255, 255, 255, 0.7)"
  >
    <!-- 顶部标题栏 -->
    <div class="editor-header">
      <el-button text :icon="ArrowLeft" class="back-btn" @click="handleCancel">
        Back
      </el-button>
      <span class="editor-title">Dashboard Layout Editor</span>
    </div>

    <!-- 编辑器主体 -->
    <div v-if="!loading && ready" class="editor-body">
      <DashboardEditor
        :config="config"
        :collectors="collectors"
        @save="onSave"
        @cancel="handleCancel"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, onMounted } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ArrowLeft } from '@element-plus/icons-vue'
import DashboardEditor from './detail/components/DashboardEditor.vue'
import { DEFAULT_DASHBOARD } from './detail/components/defaultDashboard'
import { normalizeDashboardConfig } from './detail/components/dashboardMigrate'
import { useAuth } from '@/composables/useAuth'
import { getCollectors, getDashboard, saveDashboard } from '@/api/joblens'
import type { DashboardConfigV2, CollectorMeta } from '@/api/joblens'
import { showError } from '@/utils/errors'

const router = useRouter()
const { isAdmin } = useAuth()

// 全局共享配置 uid
const DASHBOARD_UID = 'job-detail-default'
const DASHBOARD_TITLE = 'Job Detail'

// ---- 响应式状态 ----
const loading = ref(true)
const ready = ref(false)
const config = ref<DashboardConfigV2>(DEFAULT_DASHBOARD)
const collectors = ref<CollectorMeta[]>([])

// ---- 保存处理 ----
async function onSave(newConfig: DashboardConfigV2): Promise<void> {
  try {
    await saveDashboard(DASHBOARD_UID, DASHBOARD_TITLE, newConfig)
    ElMessage.success('Layout saved')
    router.back()
  } catch (err) {
    // 403(无权限)或其他:提示错误,保留页面不跳转
    showError(err, 'Failed to save layout')
  }
}

// ---- 取消/返回 ----
function handleCancel(): void {
  router.back()
}

// ---- 初始化加载 ----
onMounted(async () => {
  // 权限校验:非 admin 直接访问时提示并跳回
  if (!isAdmin) {
    ElMessage.warning('No permission to edit the layout')
    router.replace('/joblens')
    return
  }

  try {
    // 并行加载 collectors 与 dashboard 配置
    const [collectorsRes, dashboardRow] = await Promise.all([
      getCollectors(),
      getDashboard(DASHBOARD_UID),
    ])
    collectors.value = collectorsRes

    if (dashboardRow?.config) {
      try {
        config.value = normalizeDashboardConfig(JSON.parse(dashboardRow.config))
      } catch {
        // 解析失败用默认配置(深拷贝)
        config.value = JSON.parse(JSON.stringify(DEFAULT_DASHBOARD))
      }
    } else {
      // 404 或无 config 字段:用默认配置(深拷贝)
      config.value = JSON.parse(JSON.stringify(DEFAULT_DASHBOARD))
    }

    ready.value = true
  } catch {
    // getCollectors 或 getDashboard 异常:仍尝试用默认配置渲染编辑器
    // collectors 为空时面板库为空,但用户至少能看到当前布局
    config.value = JSON.parse(JSON.stringify(DEFAULT_DASHBOARD))
    ready.value = true
  } finally {
    loading.value = false
  }
})
</script>

<style scoped>
/* 页面容器:全屏,浅灰背景 */
.layout-editor-container {
  width: 100%;
  min-height: calc(100vh - var(--header-height));
  background-color: var(--bg-color);
  padding: var(--spacing-lg);
  box-sizing: border-box;
}

/* 顶部标题栏 */
.editor-header {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  margin-bottom: var(--spacing-md);
}

.back-btn {
  color: var(--text-color-secondary);
  flex-shrink: 0;
}

.back-btn:hover {
  color: var(--primary-color);
}

.editor-title {
  font-size: var(--font-size-lg);
  font-weight: 600;
  color: var(--text-color-primary);
}

/* 编辑器主体 */
.editor-body {
  background-color: var(--bg-color-white);
  border-radius: var(--border-radius-md);
  box-shadow: var(--shadow-sm);
  padding: var(--spacing-md);
  min-height: 600px;
}

/* 响应式:移动端缩小内边距 */
@media (max-width: 768px) {
  .layout-editor-container {
    padding: var(--spacing-md);
  }

  .editor-body {
    padding: var(--spacing-sm);
  }
}
</style>
