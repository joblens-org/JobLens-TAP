<template>
  <!--
    FileTreeNode - 文件树节点（递归组件）
    支持文件夹展开/折叠、文件选中、路径复制
    复刻自 baseline 5605105 的 FileTreeNode.vue,路径调整到 panels/ 下
  -->
  <div class="tree-node">
    <div
      class="node-content"
      :style="{ paddingLeft: depth * 16 + 'px' }"
      :class="{ 'node-selected': isSelected && node.type !== 'folder' }"
      role="button"
      tabindex="0"
      :aria-expanded="isFolder ? isOpen : undefined"
      :aria-label="node.type === 'folder' ? `${isOpen ? 'Collapse' : 'Expand'} ${node.name}` : `Select ${node.name}`"
      @click="handleToggle"
      @keydown.enter.prevent="handleToggle"
      @keydown.space.prevent="handleToggle"
    >
      <span class="node-icon">
        <template v-if="node.type === 'folder'">
          <el-icon class="icon-folder">
            <FolderOpened v-if="isOpen" />
            <Folder v-else />
          </el-icon>
        </template>
        <template v-else>
          <el-icon class="icon-file"><Document /></el-icon>
        </template>
      </span>
      <span class="node-name">{{ node.name }}</span>
      <!-- .stop 阻止事件冒泡，避免触发节点点击逻辑 -->
      <button
        v-if="node.type !== 'folder' && node.path"
        class="copy-path-btn"
        title="Copy path"
        aria-label="Copy file path"
        @click.stop="copyPath"
      >
        <el-icon><CopyDocument /></el-icon>
      </button>
    </div>

    <div v-if="isFolder && isOpen" class="node-children">
      <FileTreeNode
        v-for="(child, index) in node.children"
        :key="(child.path || '') + index"
        :node="child"
        :depth="depth + 1"
        :selected-path="selectedPath"
        @file-click="handleFileClick"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed } from 'vue'
import { ElMessage } from 'element-plus'
import { CopyDocument, Document, Folder, FolderOpened } from '@element-plus/icons-vue'
import type { TreeNode } from '@/utils/format'

// ---- Props 定义 ----
const props = withDefaults(
  defineProps<{
    /** 树节点数据 */
    node: TreeNode
    /** 当前缩进深度 */
    depth?: number
    /** 当前选中的文件路径 */
    selectedPath?: string
  }>(),
  {
    depth: 0,
    selectedPath: '',
  }
)

// ---- Emits 定义 ----
const emit = defineEmits<{
  /** 文件点击事件 */
  'file-click': [node: TreeNode]
}>()

// ---- 响应式状态 ----
const isOpen = ref(false)

// ---- 计算属性 ----
const isFolder = computed(() => props.node.type === 'folder')

const isSelected = computed(() => {
  // 只有文件节点才判断选中状态，文件夹不高亮
  return props.node.path === props.selectedPath
})

// ---- 事件处理 ----

/** 节点点击：文件夹展开/折叠，文件触发 file-click */
function handleToggle() {
  if (isFolder.value) {
    isOpen.value = !isOpen.value
  } else {
    emit('file-click', props.node)
  }
}

/** 转发子组件的 file-click 事件 */
function handleFileClick(node: TreeNode) {
  emit('file-click', node)
}

/** 复制文件路径到剪贴板 */
async function copyPath() {
  if (!props.node.path) {
    ElMessage.warning('This file has no valid path to copy')
    return
  }

  // 优先使用现代 clipboard API
  if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
    try {
      await navigator.clipboard.writeText(props.node.path)
      ElMessage.success('Path copied to clipboard')
      return
    } catch {
      // 静默降级到回退方案
    }
  }

  // 回退方案：hidden textarea + document.execCommand('copy')
  let textarea: HTMLTextAreaElement | null = null
  try {
    textarea = document.createElement('textarea')
    textarea.value = props.node.path
    textarea.style.position = 'fixed'
    textarea.style.left = '-9999px'
    textarea.style.top = '-9999px'
    document.body.appendChild(textarea)
    textarea.focus()
    textarea.select()
    const success = document.execCommand('copy')
    if (success) {
      ElMessage.success('Path copied to clipboard')
    } else {
      ElMessage.error('Copy failed, please copy the path manually')
    }
  } catch {
    ElMessage.error('Copy failed, please copy the path manually')
  } finally {
    if (textarea && textarea.parentNode) {
      textarea.parentNode.removeChild(textarea)
    }
  }
}
</script>

<style scoped>
/* ---- 节点行 ----
   悬停高亮、选中蓝色背景 */
.node-content {
  display: flex;
  align-items: center;
  width: 100%;
  box-sizing: border-box;
  padding: 4px 8px;
  cursor: pointer;
  transition: background 0.2s;
  white-space: nowrap;
  border-radius: var(--border-radius-sm);
}

.node-content:hover {
  background-color: #eef5ff;
  color: var(--text-color-primary);
}

.node-content:focus-visible {
  outline: 2px solid var(--primary-color);
  outline-offset: 2px;
}

.node-selected {
  background-color: var(--primary-color);
  color: var(--bg-color-white) !important;
}

.node-content.node-selected:hover {
  background-color: var(--primary-color-dark);
  color: var(--bg-color-white) !important;
}

.node-selected .node-name {
  color: var(--bg-color-white) !important;
}

.node-content:hover .node-name {
  color: var(--text-color-primary);
}

.node-content.node-selected:hover .node-name {
  color: var(--bg-color-white) !important;
}

.node-selected .icon-file {
  color: var(--bg-color-white) !important;
}

.node-content.node-selected:hover .icon-file {
  color: var(--bg-color-white) !important;
}

.node-selected .copy-path-btn {
  color: var(--bg-color-white);
}

.node-selected .copy-path-btn:hover {
  background-color: var(--primary-color-dark);
}

/* ---- 图标区 ----
   文件夹黄色、文件默认 */
.node-icon {
  margin-right: var(--spacing-sm);
  font-size: var(--font-size-lg);
  display: inline-flex;
  align-items: center;
}

.icon-folder {
  color: var(--color-warning);
}

/* ---- 文件名 ----
   溢出省略号 */
.node-name {
  font-size: var(--font-size-md);
  color: var(--text-color-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  flex: 1;
  margin-right: var(--spacing-sm);
}

/* ---- 子节点 ----
   缩进 */
.node-children {
  margin-left: var(--spacing-sm);
}

/* ---- 复制按钮 ----
   透明背景，悬停显示 */
.copy-path-btn {
  border: none;
  background: transparent;
  cursor: pointer;
  font-size: var(--font-size-md);
  padding: 2px 6px;
  border-radius: var(--border-radius-sm);
  color: var(--text-color-regular);
  transition: all 0.2s;
}

.copy-path-btn:hover {
  background-color: var(--bg-color);
  color: var(--primary-color);
}

.copy-path-btn:active {
  background-color: var(--border-color-lighter);
}
</style>
