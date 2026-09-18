<template>
  <!--
    App.vue - 根组件
    仅作为路由出口，不包含全局布局。
    每个路由页面自行管理布局结构
    （如 JobLens 布局在 views/joblens/index.vue 中）。
  -->
  <router-view />
</template>

<script setup lang="ts">
// 根组件无额外逻辑，路由由 router/index.ts 管理
</script>