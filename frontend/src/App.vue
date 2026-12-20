<template>
  <!--
    App.vue - 根组件
    仅作为路由出口，不包含全局布局。
    每个路由页面自行管理布局结构
    （如 JobLens 布局在 views/joblens/index.vue 中）。
  -->
  <el-alert
    v-if="serviceUnavailable"
    data-testid="service-unavailable-banner"
    class="service-unavailable-banner"
    type="error"
    :closable="false"
    show-icon
    title="Service temporarily unavailable"
  >
    <div class="service-unavailable-body">
      <span>{{ serviceDetail }}</span>
      <el-button link type="primary" size="small" @click="retryService">Retry</el-button>
    </div>
  </el-alert>
  <router-view />
</template>

<script setup lang="ts">
import { useServiceAvailability } from '@/composables/useServiceAvailability'

const { unavailable: serviceUnavailable, detail: serviceDetail } = useServiceAvailability()

/** 依赖恢复前最直接的恢复动作：重新加载当前页面。 */
function retryService(): void {
  window.location.reload()
}
</script>

<style scoped>
.service-unavailable-banner {
  position: fixed;
  top: 0;
  right: 0;
  left: 0;
  z-index: 3000;
  border-radius: 0;
}

.service-unavailable-body {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--spacing-sm);
}
</style>
