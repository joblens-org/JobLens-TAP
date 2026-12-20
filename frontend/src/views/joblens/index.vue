<!--
  JobLens 布局壳 — 顶部导航 + 路由出口
  路由: /joblens → 子路由渲染在此组件内
-->
<template>
  <div class="joblens-layout">
    <!-- 顶部导航栏 -->
    <AppHeader
      title="JobLens"
      :show-return="false"
      @logout-click="handleLogout"
    />

    <!-- 子路由出口（JobList / JobDetail 等） -->
    <main class="joblens-main">
      <router-view />
    </main>
  </div>
</template>

<script setup lang="ts">
/**
 * JobLens 布局壳
 * 职责: 提供统一的顶部导航栏 + 路由出口容器
 * 具体的页面逻辑由子路由组件负责
 */
import { useRouter } from 'vue-router'
import AppHeader from '@/components/AppHeader.vue'

const router = useRouter()

/** 登出按钮点击处理 */
function handleLogout() {
  // AppHeader 内部已调用 useAuth().logout()
  router.push('/login')
}
</script>

<style scoped>
/* ---- 布局容器 ----
   全屏 flex 列布局，顶部固定导航栏 */
.joblens-layout {
  display: flex;
  flex-direction: column;
  min-height: 100vh;
  background: var(--bg-color);
}

/* ---- 主内容区 ----
   导航栏高度 56px 的 offset，撑满剩余空间 */
.joblens-main {
  flex: 1;
  margin-top: var(--header-height);
  overflow: auto;
}
</style>