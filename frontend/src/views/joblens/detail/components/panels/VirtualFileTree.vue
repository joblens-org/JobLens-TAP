<template>
  <el-auto-resizer>
    <template #default="{ height }">
      <el-tree-v2 :data="rows" :height="height || 300" :props="mapping" :current-node-key="selectedPath" highlight-current @node-click="select">
        <template #default="{ data }">
          <span :title="data.path">{{ data.name }}</span>
          <el-button v-if="data.type !== 'folder'" text size="small" aria-label="Copy file path" @click.stop="copy(data.path)">Copy</el-button>
        </template>
      </el-tree-v2>
    </template>
  </el-auto-resizer>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { ElMessage } from 'element-plus'
import type { TreeNode } from '@/utils/format'
const props = defineProps<{ nodes: TreeNode[]; selectedPath: string }>()
const emit = defineEmits<{ 'file-click': [node: TreeNode] }>()
const mapping = { value: 'key', label: 'name', children: 'children' }
type Row = TreeNode & { key: string; children?: Row[] }
function mapNodes(nodes: TreeNode[], parent = ''): Row[] {
  return nodes.map(node => {
    const key = `${parent}/${node.name}`
    return { ...node, key: node.path || key, children: mapNodes(node.children ?? [], key) }
  })
}
const rows = computed(() => mapNodes(props.nodes))
function select(node: Row) { if (node.type !== 'folder') emit('file-click', node) }
async function copy(path: string) {
  try { await navigator.clipboard.writeText(path); ElMessage.success('Path copied') }
  catch (error) { if (error instanceof Error) ElMessage.error('Copy failed; select the path to copy manually'); else throw error }
}
</script>
