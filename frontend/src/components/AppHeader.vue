<template>
  <!--
    AppHeader - 顶部导航栏
    替代旧版 secondHeadNav (2645行)，仅保留: 标题、用户信息、权限标签、登出
    使用 Element Plus el-header + useAuth composable
  -->
  <el-header class="app-header" :height="headerHeight">
    <!-- 左侧区域: 返回按钮 + 应用标题 -->
    <div class="header-left">
      <el-button
        v-if="showReturn"
        text
        :icon="ArrowLeft"
        class="return-btn"
        @click="handleReturn"
      >
        {{ returnText }}
      </el-button>

      <span class="app-title" @click="handleTitleClick">
        {{ title }}
      </span>
    </div>

    <!-- 右侧区域: 用户信息下拉菜单 -->
    <div class="header-right">
      <el-dropdown
        v-if="isAuthenticated"
        trigger="click"
        class="user-dropdown"
        @command="handleUserMenuCommand"
      >
        <!-- 触发区: 头像 + 用户名 + 角色标签 -->
        <div class="user-info">
          <el-avatar :size="28" :icon="UserFilled" class="user-avatar" />
          <span class="username">{{ username }}</span>
          <el-tag
            :type="isAdmin ? 'danger' : 'info'"
            size="small"
            class="role-tag"
            disable-transitions
          >
            {{ isAdmin ? 'Admin' : 'User' }}
          </el-tag>
          <el-icon class="dropdown-caret"><ArrowDown /></el-icon>
        </div>
        <!-- 下拉菜单项 -->
        <template #dropdown>
          <el-dropdown-menu>
            <el-dropdown-item command="cluster-overview">
              集群总览
            </el-dropdown-item>
            <el-dropdown-item v-if="isAdmin && adminOverviewEnabled" command="admin-overview">
              资源与作业总览
            </el-dropdown-item>
            <el-dropdown-item v-if="isAdmin" command="layout">
              Edit Layout
            </el-dropdown-item>
            <el-dropdown-item command="logout" divided>
              Logout
            </el-dropdown-item>
          </el-dropdown-menu>
        </template>
      </el-dropdown>
    </div>
  </el-header>
</template>

<script setup lang="ts">
import { useRouter } from 'vue-router'
import { ArrowLeft, ArrowDown, UserFilled } from '@element-plus/icons-vue'
import { useAuth } from '@/composables/useAuth'
import { adminOverviewEnabled } from '@/domain/featureFlags'

// ---- Props 定义 ----
const props = withDefaults(defineProps<{
  title?: string
  showReturn?: boolean
  returnText?: string
  returnPath?: string
}>(), {
  title: 'JobLens',
  showReturn: false,
  returnText: 'Back',
  returnPath: '/joblens'
})

// ---- Emits 定义 ----
const emit = defineEmits<{
  'logout-click': []
  'title-click': []
}>()

// ---- 常量 ----
const headerHeight = '56px'

// ---- 依赖注入 ----
const router = useRouter()
const { username, isAdmin, isAuthenticated, logout } = useAuth()

// ---- 事件处理 ----
function handleReturn() {
  router.push(props.returnPath)
}

function handleTitleClick() {
  emit('title-click')
  router.push('/joblens')
}

/** 用户下拉菜单命令分发 */
function handleUserMenuCommand(command: string): void {
  if (command === 'cluster-overview') {
    router.push('/joblens/overview')
  } else if (command === 'admin-overview' && isAdmin.value && adminOverviewEnabled) {
    router.push('/joblens/admin/overview')
  } else if (command === 'layout') {
    router.push('/joblens/dashboard-layout')
  } else if (command === 'logout') {
    emit('logout-click')
    logout()
  }
}
</script>

<style scoped>
/* ---- 头部容器 ----
   固定顶部，高度 56px，白色背景 + 底部阴影
   使用设计令牌 --header-height 与全局一致 */
.app-header {
  position: fixed;
  top: 0;
  left: 0;
  right: 0;
  z-index: 1000;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 var(--spacing-lg);
  background: var(--bg-color-white);
  box-shadow: var(--shadow-sm);
  border-bottom: 1px solid var(--border-color-light);
}

/* ---- 左侧区域 ----
   返回按钮 + 标题，居中对齐，允许收缩 */
.header-left {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  min-width: 0;
}

.return-btn {
  flex-shrink: 0;
  color: var(--text-color-secondary);
}

.return-btn:hover {
  color: var(--primary-color);
}

.app-title {
  font-size: var(--font-size-lg);
  font-weight: 600;
  color: var(--text-color-primary);
  cursor: pointer;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  user-select: none;
}

.app-title:hover {
  color: var(--primary-color);
}

/* ---- 右侧区域 ----
   用户下拉菜单触发区 */
.header-right {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  flex-shrink: 0;
}

/* 用户下拉菜单容器 */
.user-dropdown {
  cursor: pointer;
  outline: none;
}

/* 用户信息胶囊(下拉触发区): 头像 + 用户名 + 角色标签 + 下拉箭头 */
.user-info {
  display: flex;
  align-items: center;
  gap: var(--spacing-sm);
  padding: var(--spacing-xs) var(--spacing-md);
  border-radius: 100px;
  background: var(--bg-color);
  transition: background-color var(--transition-fast);
}

.user-info:hover {
  background: var(--primary-color-light);
}

.user-avatar {
  flex-shrink: 0;
}

.username {
  font-size: var(--font-size-sm);
  color: var(--text-color-regular);
  max-width: 120px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.role-tag {
  flex-shrink: 0;
}

/* 下拉箭头图标 */
.dropdown-caret {
  flex-shrink: 0;
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
}

/* ---- 响应式断点 ----
   移动端缩小间距、隐藏用户名 */
@media (max-width: 768px) {
  .app-header {
    padding: 0 var(--spacing-md);
  }

  .app-title {
    font-size: var(--font-size-md);
  }

  .user-info {
    padding: var(--spacing-xs) var(--spacing-sm);
  }
}

@media (max-width: 480px) {
  .username {
    display: none;
  }
}
</style>
