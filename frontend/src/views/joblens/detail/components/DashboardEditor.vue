<template>
  <!--
    DashboardEditor v2 - 管理员多标签看板布局编辑器
    顶部标签栏:切换/添加/删除/重命名标签(至少保留 1 个)。
    左侧面板库(遍历 collectors.outputs)+ 中间 GridStackPanel 拖拽 + 底部保存/取消。
    面板的增删/拖拽只作用于当前编辑标签(activeEditTab)的 panels。
    新面板 grid {x:0,y:0,w,h},配合 GridStackPanel float:false 自动塌缩到顶部空位。
  -->
  <div class="dashboard-editor">
    <!-- 顶部标签栏:el-tabs editable 提供 add/remove,#label 插槽支持双击重命名 -->
    <el-tabs
      v-model="activeEditTabId"
      type="card"
      editable
      class="editor-tabs"
      @edit="handleTabEdit"
    >
      <el-tab-pane
        v-for="tab in localConfig.tabs"
        :key="tab.id"
        :name="tab.id"
        :closable="localConfig.tabs.length > 1"
      >
        <template #label>
          <div class="tab-label-wrapper" @dblclick.stop="startRename(tab.id)">
            <el-input
              v-if="renamingTabId === tab.id"
              :ref="focusOnMount"
              v-model="renamingValue"
              size="small"
              class="tab-rename-input"
              @click.stop
              @blur="commitRename"
              @keyup.enter="commitRename"
              @keyup.esc="cancelRename"
            />
            <span v-else class="tab-label-text">{{ tab.label }}</span>
          </div>
        </template>
      </el-tab-pane>
    </el-tabs>

    <!-- 主体:面板库 + 编辑画布 -->
    <div class="editor-body">
      <!-- 左侧面板库 -->
      <aside class="panel-library">
        <div class="library-header">Panel Library</div>
        <div class="library-list">
          <template v-for="collector in collectors" :key="collector.id">
            <div
              v-for="output in panelLibraryItems(collector.id, collector.outputs)"
              :key="`${collector.id}-${output.key}`"
              class="library-item"
              :title="`${collector.id} / ${output.output} / ${output.name}`"
              role="button"
              tabindex="0"
              @click="addPanel(collector, output)"
              @keydown.enter.prevent="addPanel(collector, output)"
              @keydown.space.prevent="addPanel(collector, output)"
            >
              <div class="library-item-name">{{ output.name }}</div>
              <div class="library-item-meta">
                <span class="library-item-unit">{{ output.unit }}</span>
                <span class="library-item-add">+</span>
              </div>
            </div>
          </template>
        </div>
      </aside>

      <!-- 中间编辑画布 -->
      <div class="editor-canvas">
        <GridStackPanel
          :panels="activeTabPanels"
          :editable="true"
          @layout-changed="onLayoutChanged"
        >
          <template
            v-for="panel in activeTabPanels"
            :key="panel.id"
            #[`panel-${panel.id}`]
          >
            <div class="editor-panel">
              <button
                class="panel-remove-btn"
                title="Remove panel"
                @click.stop="removePanel(panel.id)"
              >
                &times;
              </button>
              <div class="panel-preview-title">{{ panel.title }}</div>
              <div class="panel-preview-meta">
                {{ panel.metric.collector }} / {{ panel.metric.output }}
              </div>
            </div>
          </template>
        </GridStackPanel>
      </div>
    </div>

    <!-- 底部按钮行 -->
    <div class="editor-footer">
      <el-button @click="emit('cancel')">Cancel</el-button>
      <el-button type="primary" @click="handleSave">Save</el-button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed } from 'vue'
import { ElButton, ElMessage } from 'element-plus'
import GridStackPanel from '@/components/GridStackPanel.vue'
// GridStackPanel 回传的 PanelConfig.type 是 string,与 api 层联合类型不兼容,单独导入作参数类型
import type { PanelConfig as GridPanelConfig } from '@/components/GridStackPanel.vue'
import type {
  DashboardConfigV2,
  PanelConfig,
  CollectorMeta,
} from '@/api/joblens'
import { panelLibraryItems, type PanelLibraryItem } from '@/domain/ioPanels'

// ---- Props 定义 ----
const props = defineProps<{
  /** 当前配置 v2(组件内部深拷贝为 localConfig,编辑过程不影响原 config) */
  config: DashboardConfigV2
  /** 面板库数据源:每个 collector 的 outputs 展开为可添加项 */
  collectors: CollectorMeta[]
}>()

// ---- Emits 定义 ----
const emit = defineEmits<{
  /** 保存:回传编辑后的 v2 整份配置,父组件负责持久化 */
  save: [config: DashboardConfigV2]
  /** 取消:父组件退出编辑模式(无需重新加载,config 未被修改) */
  cancel: []
}>()

// ---- 本地配置副本 ----
// 组件自洽:深拷贝 props.config,不依赖父组件传入深拷贝
// 所有增删改都在此副本上进行,保存时回传新对象,父组件原 config 不受影响
const localConfig = ref<DashboardConfigV2>(JSON.parse(JSON.stringify(props.config)))

// ---- 当前编辑标签 id ----
// 初始为第一个 tab,面板库/画布的所有操作都作用于此 tab 的 panels
const activeEditTabId = ref<string>(localConfig.value.tabs[0]?.id ?? '')

// ---- 当前编辑标签的 panels ----
// GridStackPanel 绑定此 computed,切换 tab 时画布自动切换到对应 panels
const activeTabPanels = computed<PanelConfig[]>(() => {
  const tab = localConfig.value.tabs.find(t => t.id === activeEditTabId.value)
  return tab?.panels ?? []
})

// ---- 重命名状态 ----
// renamingTabId 非 null 时,对应 tab 的 label 切换为 el-input
const renamingTabId = ref<string | null>(null)
const renamingValue = ref('')

// el-input 挂载时自动聚焦(稳定函数引用,避免每次渲染都触发 focus)
function focusOnMount(el: unknown): void {
  if (el && typeof (el as { focus?: unknown }).focus === 'function') {
    ;(el as { focus: () => void }).focus()
  }
}

// ---- 面板 id 计数器 ----
// 配合 Date.now() 保证同毫秒内多次添加的唯一性
let panelCounter = 0

// ---- 标签 id 计数器 ----
// 配合 Date.now() 保证同毫秒内多次添加的唯一性
let tabCounter = 0

// ---- 添加面板 ----
// 新面板 grid {x:0,y:0,w,h},float:false 下 GridStack 自动塌缩到顶部空位,不产生 y=999 超长
function addPanel(collector: CollectorMeta, output: PanelLibraryItem): void {
  panelCounter++
  const type = output.type
  const newPanel: PanelConfig = {
    id: `panel-${Date.now()}-${panelCounter}`,
    type,
    title: output.name,
    // fileio/gpu 宽度占满 12 列;其余占 6 列
    grid: { x: 0, y: 0, w: ['fileio', 'gpu', 'ioheat', 'fsmeta'].includes(type) ? 12 : 6, h: type === 'fileio' ? 10 : type === 'gpu' || type === 'ioheat' ? 8 : 5 },
    metric: { collector: collector.id, output: output.output },
    // 写入采集器元数据里的单位,供 LinePanel 自适应字节缩放
    options: { ...output.options },
  }
  localConfig.value = {
    ...localConfig.value,
    tabs: localConfig.value.tabs.map(t =>
      t.id === activeEditTabId.value
        ? { ...t, panels: [...t.panels, newPanel] }
        : t,
    ),
  }
}

// ---- 删除面板 ----
function removePanel(id: string): void {
  localConfig.value = {
    ...localConfig.value,
    tabs: localConfig.value.tabs.map(t =>
      t.id === activeEditTabId.value
        ? { ...t, panels: t.panels.filter(p => p.id !== id) }
        : t,
    ),
  }
}

// ---- 拖拽/缩放后同步 grid 坐标 ----
// GridStackPanel 回传的 panels 仅 grid 坐标可信,其他元数据以本地为准
// 只更新当前编辑标签的 panels 坐标,其他标签不受影响
function onLayoutChanged(panels: GridPanelConfig[]): void {
  const gridMap = new Map(panels.map(p => [p.id, p.grid]))
  localConfig.value = {
    ...localConfig.value,
    tabs: localConfig.value.tabs.map(t =>
      t.id === activeEditTabId.value
        ? {
            ...t,
            panels: t.panels.map(p => {
              const newGrid = gridMap.get(p.id)
              return newGrid ? { ...p, grid: newGrid } : p
            }),
          }
        : t,
    ),
  }
}

// ---- 标签栏:el-tabs @edit(add/remove) ----
function handleTabEdit(targetName: string | number | undefined, action: 'add' | 'remove'): void {
  if (action === 'add') {
    addTab()
  } else if (action === 'remove') {
    removeTab(String(targetName))
  }
}

// ---- 添加标签 ----
// 新增空标签并切换为当前编辑标签
function addTab(): void {
  tabCounter++
  const newTab = {
    id: `tab-${Date.now()}-${tabCounter}`,
    label: 'New Tab',
    panels: [] as PanelConfig[],
  }
  localConfig.value = {
    ...localConfig.value,
    tabs: [...localConfig.value.tabs, newTab],
  }
  activeEditTabId.value = newTab.id
}

// ---- 删除标签 ----
// 至少保留 1 个标签;最后一个不可删,el-tabs closable 已禁用,此处再防呆
function removeTab(id: string): void {
  if (localConfig.value.tabs.length <= 1) {
    ElMessage.warning('At least one tab is required')
    return
  }
  const idx = localConfig.value.tabs.findIndex(t => t.id === id)
  const tabs = localConfig.value.tabs.filter(t => t.id !== id)
  localConfig.value = { ...localConfig.value, tabs }
  // 切到相邻标签:优先同位置,越界则取最后一个
  if (activeEditTabId.value === id) {
    const newIdx = Math.min(idx, tabs.length - 1)
    activeEditTabId.value = tabs[newIdx]?.id ?? tabs[0]?.id ?? ''
  }
}

// ---- 开始重命名标签 ----
function startRename(id: string): void {
  const tab = localConfig.value.tabs.find(t => t.id === id)
  if (!tab) return
  renamingTabId.value = id
  renamingValue.value = tab.label
}

// ---- 确认重命名 ----
// 空值不提交(保留原 label)
function commitRename(): void {
  if (renamingTabId.value === null) return
  const id = renamingTabId.value
  const label = renamingValue.value.trim()
  if (label) {
    localConfig.value = {
      ...localConfig.value,
      tabs: localConfig.value.tabs.map(t =>
        t.id === id ? { ...t, label } : t,
      ),
    }
  }
  renamingTabId.value = null
  renamingValue.value = ''
}

// ---- 取消重命名 ----
function cancelRename(): void {
  renamingTabId.value = null
  renamingValue.value = ''
}

// ---- 保存 ----
// 发出深拷贝,避免父组件持有的 config 与本地 localConfig 共享引用
function handleSave(): void {
  emit('save', JSON.parse(JSON.stringify(localConfig.value)))
}
</script>

<style scoped>
/* 编辑器容器:纵向 flex,撑满父级 */
.dashboard-editor {
  display: flex;
  flex-direction: column;
  gap: var(--spacing-md);
  height: 100%;
  min-height: 480px;
}

/* 顶部标签栏:隐藏 el-tabs 内容区(仅用作标签条) */
.editor-tabs :deep(.el-tabs__content) {
  display: none;
}

/* 标签标题容器:双击触发重命名 */
.tab-label-wrapper {
  display: inline-flex;
  align-items: center;
  min-width: 60px;
}

/* 重命名输入框:紧凑尺寸 */
.tab-rename-input {
  width: 100px;
}

/* 重命名输入框:覆盖 el-input 默认外边距 */
.tab-rename-input :deep(.el-input__wrapper) {
  padding: 0 8px;
}

/* 主体:左右分栏 */
.editor-body {
  display: flex;
  gap: var(--spacing-md);
  flex: 1;
  min-height: 0;
}

/* 左侧面板库 */
.panel-library {
  width: 240px;
  flex-shrink: 0;
  background-color: var(--bg-color-white);
  border-radius: var(--border-radius-md);
  box-shadow: var(--shadow-sm);
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

.library-header {
  padding: var(--spacing-md);
  font-size: var(--font-size-lg);
  font-weight: 600;
  color: var(--text-color-primary);
  border-bottom: 1px solid var(--border-color-lighter);
}

.library-list {
  flex: 1;
  overflow-y: auto;
  padding: var(--spacing-sm);
}

.library-item {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding: var(--spacing-sm) var(--spacing-md);
  margin-bottom: var(--spacing-xs);
  border-radius: var(--border-radius-sm);
  background-color: var(--bg-color);
  cursor: pointer;
  transition: background-color var(--transition-fast);
}

.library-item:hover {
  background-color: var(--primary-color-light);
}

.library-item-name {
  font-size: var(--font-size-md);
  color: var(--text-color-primary);
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.library-item-meta {
  display: flex;
  align-items: center;
  gap: var(--spacing-xs);
  flex-shrink: 0;
}

.library-item-unit {
  font-size: var(--font-size-sm);
  color: var(--text-color-secondary);
}

.library-item-add {
  color: var(--primary-color);
  font-size: var(--font-size-lg);
  font-weight: 600;
}

/* 中间编辑画布 */
.editor-canvas {
  flex: 1;
  min-width: 0;
  background-color: var(--bg-color-white);
  border-radius: var(--border-radius-md);
  box-shadow: var(--shadow-sm);
  padding: var(--spacing-md);
  overflow: auto;
}

/* 面板预览(编辑态占位):浅色背景 + 居中标题 */
.editor-panel {
  position: relative;
  width: 100%;
  height: 100%;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: var(--spacing-xs);
  background-color: var(--bg-color);
  border-radius: var(--border-radius-sm);
}

/* 删除按钮:悬浮显示,绝对定位右上角 */
.panel-remove-btn {
  position: absolute;
  top: 4px;
  right: 4px;
  width: 22px;
  height: 22px;
  border: none;
  border-radius: 50%;
  background-color: var(--color-danger);
  color: var(--bg-color-white);
  font-size: 14px;
  line-height: 1;
  cursor: pointer;
  opacity: 0;
  transition: opacity var(--transition-fast);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 10;
}

/* gridstack 项 hover 时显示删除按钮(gridstack 生成的 .grid-stack-item 容器) */
.grid-stack-item:hover .panel-remove-btn {
  opacity: 1;
}

.panel-preview-title {
  font-size: var(--font-size-md);
  font-weight: 600;
  color: var(--text-color-primary);
  text-align: center;
  padding: 0 var(--spacing-md);
}

.panel-preview-meta {
  font-size: var(--font-size-sm);
  color: var(--text-color-secondary);
  font-family: 'Courier New', monospace;
}

/* 底部按钮行 */
.editor-footer {
  display: flex;
  justify-content: flex-end;
  gap: var(--spacing-sm);
  padding: var(--spacing-md);
  background-color: var(--bg-color-white);
  border-radius: var(--border-radius-md);
  box-shadow: var(--shadow-sm);
}

/* 响应式:移动端面板库横向变纵向,限制高度 */
@media (max-width: 768px) {
  .editor-body {
    flex-direction: column;
  }

  .panel-library {
    width: 100%;
    height: 200px;
  }
}
</style>
