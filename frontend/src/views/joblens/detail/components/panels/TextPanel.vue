<template>
  <!--
    TextPanel - 纯文本子面板
    内容来自 panel.options?.content ?? panel.title
-->
  <div class="text-panel">
    {{ content }}
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { PanelConfig } from '@/api/joblens'

// ---- Props 定义 ----
const props = defineProps<{
  panel: PanelConfig
  sectionData: any
}>()

// ---- 文本内容 ----
const content = computed<string>(() => {
  const c = props.panel.options?.content
  return typeof c === 'string' ? c : props.panel.title
})
</script>

<style scoped>
.text-panel {
  padding: var(--spacing-md);
  font-size: var(--font-size-md);
  color: var(--text-color-primary);
  line-height: 1.6;
  word-break: break-word;
}
</style>
