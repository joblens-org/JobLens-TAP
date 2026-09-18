<template>
  <!--
    GridStackPanel - gridstack 薄封装布局组件
    直接使用 gridstack 核心 API(GridStack.init),不依赖第三方 wrapper 包。
    面板内容由父组件通过具名插槽 'panel-<id>' 提供,本组件只负责布局与拖拽缩放。
    gridstack v13 静态 DOM 模式:子节点声明 gs-x/gs-y/gs-w/gs-h,init 时自动接管位置。
  -->
  <div ref="gridEl" class="grid-stack grid-stack-panel">
    <div
      v-for="panel in panels"
      :key="panel.id"
      class="grid-stack-item"
      :gs-id="panel.id"
      :gs-x="panel.grid?.x ?? 0"
      :gs-y="panel.grid?.y ?? 0"
      :gs-w="panel.grid?.w ?? 4"
      :gs-h="panel.grid?.h ?? 4"
    >
      <div class="grid-stack-item-content">
        <!-- 具名插槽 panel-<id> 暴露当前 panel;缺省回退到标题占位 -->
        <slot :name="'panel-' + panel.id" :panel="panel">
          <div class="panel-placeholder">{{ panel.title }}</div>
        </slot>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, onMounted, onUnmounted, watch, nextTick } from 'vue'
import { GridStack } from 'gridstack'
// gridstack 类型:GridItemHTMLElement 携带 gridstackNode(运行时节点的真实坐标)
import type { GridItemHTMLElement, GridStackNode } from 'gridstack'
// gridstack 样式:组件内导入使组件自包含(vite/client 已声明 *.css 模块)
import 'gridstack/dist/gridstack.min.css'

// ---- 类型定义(本地)----
/** 面板网格坐标 */
export interface GridPos {
  x: number
  y: number
  w: number
  h: number
}

/** 指标配置:采集器 + 输出 */
export interface MetricConfig {
  collector: string
  output: string
}

/** 单个面板配置:布局 + 元数据 + 可选参数 */
export interface PanelConfig {
  id: string
  type: string
  title: string
  grid: GridPos
  metric: MetricConfig
  options?: Record<string, unknown>
}

// ---- Props 定义 ----
const props = withDefaults(defineProps<{
  /** 面板列表(含布局坐标) */
  panels: PanelConfig[]
  /** 是否启用拖拽/缩放,默认关闭(只读看板) */
  editable?: boolean
}>(), {
  editable: false,
})

// ---- Emits 定义 ----
const emit = defineEmits<{
  /** 拖拽/缩放结束后,回传更新后的完整 panels 数组(grid 坐标已从 DOM 读回) */
  'layoutChanged': [panels: PanelConfig[]]
}>()

// ---- 响应式状态 ----
const gridEl = ref<HTMLElement | null>(null)
let grid: GridStack | null = null

// ---- 布局变更去重 ----
// change/dragstop/resizestop 可能连续触发,用 rAF 合并成一次 emit,避免父组件重复 setState
let layoutEmitPending = false
let resizeRafId: number | null = null

/**
 * 从 grid item 节点读取真实坐标
 * gridstack v13 中拖拽/缩放后的最终坐标保存在 el.gridstackNode 上,
 * DOM 的 gs-* 属性在某些操作后可能滞后;优先用 node 值,缺失时回退 DOM 属性
 */
function readNodeCoords(el: GridItemHTMLElement, fallback: GridPos): GridPos {
  const node: GridStackNode | undefined = el.gridstackNode
  if (node) {
    return {
      x: node.x ?? fallback.x,
      y: node.y ?? fallback.y,
      w: node.w ?? fallback.w,
      h: node.h ?? fallback.h,
    }
  }
  // 兜底:node 不可用时读 DOM 属性(初始化前或极端情况下)
  return {
    x: Number(el.getAttribute('gs-x') ?? fallback.x),
    y: Number(el.getAttribute('gs-y') ?? fallback.y),
    w: Number(el.getAttribute('gs-w') ?? fallback.w),
    h: Number(el.getAttribute('gs-h') ?? fallback.h),
  }
}

// ---- 核心方法 ----

/**
 * 根据 editable 切换拖拽/缩放能力
 * enableMove/enableResize 对当前及未来 widget 生效;对静态网格为 no-op
 */
function applyEditable(): void {
  if (!grid) return
  grid.enableMove(props.editable)
  grid.enableResize(props.editable)
}

/**
 * 从 DOM 读回所有面板的最新网格坐标,合并非布局字段后返回新数组
 * 使用 getGridItems() 全量遍历,通过 gs-id 关联原 panel 元数据
 * 坐标优先取 el.gridstackNode(v13 运行时真实值),DOM gs-* 属性仅作兜底
 */
function readPanelsFromDom(): PanelConfig[] {
  if (!grid) return props.panels.map(p => ({ ...p }))
  const items = grid.getGridItems() ?? []
  const panelMap = new Map(props.panels.map(p => [p.id, p]))
  const result: PanelConfig[] = []
  for (const el of items) {
    const id = el.getAttribute('gs-id') ?? ''
    const panel = panelMap.get(id)
    if (!panel) continue
    result.push({
      ...panel,
      grid: readNodeCoords(el, panel.grid),
    })
  }
  // 兜底:补回 DOM 中缺失的面板(尚未渲染或被移除),保留原坐标
  for (const p of props.panels) {
    if (!result.some(r => r.id === p.id)) result.push({ ...p })
  }
  return result
}

/**
 * 将 panel 配置坐标同步到 gridstack runtime node
 * 用于 id 集合不变、仅坐标变化的场景(如刷新后从后端重载保存的配置):
 * Vue DOM 的 gs-* 属性已由 v-for 更新,但 gridstack 不会重新读取静态 DOM 属性,
 * 必须调用 grid.update 显式更新 runtime node,否则面板仍停在旧位置。
 *
 * 拖拽回写场景:gridstack runtime node 已是最新值,比较后跳过 update,避免事件循环。
 */
function syncPanelCoordsToGrid(panels: PanelConfig[]): void {
  if (!grid) return
  const panelMap = new Map(panels.map(p => [p.id, p]))
  const items = grid.getGridItems() ?? []
  for (const el of items) {
    const id = el.getAttribute('gs-id') ?? ''
    const panel = panelMap.get(id)
    if (!panel) continue
    const node = el.gridstackNode
    // 仅在 runtime node 坐标与 panel 配置不一致时才 update:
    // 拖拽回写时两者相同,跳过避免触发 change→layoutChanged 循环
    if (
      node &&
      node.x === panel.grid.x &&
      node.y === panel.grid.y &&
      node.w === panel.grid.w &&
      node.h === panel.grid.h
    ) {
      continue
    }
    grid.update(el, { x: panel.grid.x, y: panel.grid.y, w: panel.grid.w, h: panel.grid.h })
  }
}

/**
 * 调度一次布局变更回传(rAF 去重)
 * change/dragstop/resizestop 可能对同一操作连续触发,合并为单次 emit
 */
function scheduleLayoutEmit(): void {
  if (layoutEmitPending) return
  layoutEmitPending = true
  resizeRafId = requestAnimationFrame(() => {
    layoutEmitPending = false
    resizeRafId = null
    emit('layoutChanged', readPanelsFromDom())
  })
}

/**
 * 初始化 grid 实例并绑定 change/dragstop/resizestop 事件
 * 约定:12 列、cellHeight 80、margin 8、float false(自动塌缩,不浮空)
 * float:false 下新面板从顶部空位开始堆叠,配合 y:0 不会产生 y=899 之类的超长画布。
 * v13 中 dragstop/resizestop 在 DOM 属性更新后触发,change 在节点变化时触发;
 * 三者均可能对同一操作触发,用 rAF 合并成一次回传,保证坐标取自 gridstackNode
 */
function setupGrid(): void {
  if (!gridEl.value) return
  // GridStack.init 返回 GridStack | null(找不到容器时为 null);判空以收窄类型
  const instance = GridStack.init(
    {
      column: 12,
      cellHeight: 80,
      margin: 8,
      float: false,
      animate: true,
    },
    gridEl.value,
  )
  if (!instance) return
  grid = instance
  // change:拖拽/缩放改变布局后触发(nodes 已更新)
  // dragstop/resizestop:操作结束后触发,确保最终坐标已落盘到 gridstackNode
  instance.on('change', () => {
    scheduleLayoutEmit()
  })
  instance.on('dragstop', () => {
    scheduleLayoutEmit()
  })
  instance.on('resizestop', () => {
    scheduleLayoutEmit()
  })
  applyEditable()
}

// ---- 生命周期 ----

onMounted(() => {
  // nextTick 确保 v-for 已渲染静态 DOM 项,gridstack 才能扫描到 gs-* 属性
  nextTick(() => {
    setupGrid()
  })
})

onUnmounted(() => {
  // 取消待执行的 rAF 回传,避免组件卸载后还 emit
  if (resizeRafId !== null) {
    cancelAnimationFrame(resizeRafId)
    resizeRafId = null
    layoutEmitPending = false
  }
  // removeDOM=false:不删除 DOM 子节点;Vue 负责 v-for 节点的生命周期回收
  // (与 watch 内 destroy(false) 语义统一,避免 Vue 卸载时 grid 再删已不存在的节点)
  if (grid) {
    grid.destroy(false)
    grid = null
  }
})

// ---- 监听器 ----

// panels 引用变更(外部 config 重载):区分 id 集合变化与仅坐标变化两种情况
// 用浅监听:重载场景通常整体替换数组;深监听会在拖拽回写时形成循环
watch(
  () => props.panels,
  (newPanels, oldPanels) => {
    if (!grid) return
    const newIds = newPanels.map(p => p.id).sort().join(',')
    const oldIds = (oldPanels ?? []).map(p => p.id).sort().join(',')
    if (newIds !== oldIds) {
      // id 集合变化(增删面板):销毁旧 grid 后等待 Vue 重渲染,再重建
      grid.destroy(false) // 不删除 DOM 子节点(Vue 管其生命周期)
      grid = null
      nextTick(() => {
        setupGrid()
      })
      return
    }
    // id 集合相同:仅坐标可能变化(如刷新后从后端重载保存的配置)
    // Vue DOM 的 gs-* 属性已更新,但 gridstack runtime node 仍是旧值,
    // 需显式同步;坐标也相同时 syncPanelCoordsToGrid 内部比较会跳过,不触发循环
    syncPanelCoordsToGrid(newPanels)
  },
  { flush: 'post' },
)

// editable 切换:实时启停拖拽/缩放,无需重建 grid
watch(
  () => props.editable,
  () => {
    applyEditable()
  },
)
</script>

<style scoped>
/* 容器最小高度,避免空网格塌陷;gridstack 会通过 CSS 变量覆盖实际尺寸 */
.grid-stack-panel {
  min-height: 80px;
}

/* 默认占位内容:居中显示标题,等父组件用插槽覆盖 */
.panel-placeholder {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100%;
  color: var(--text-color-secondary, #909399);
  font-size: var(--font-size-md, 14px);
  font-weight: 600;
}
</style>
