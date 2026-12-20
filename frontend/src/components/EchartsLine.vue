<template>
  <!--
    EchartsLine - ECharts 折线图封装组件
    使用 import * as echarts 替代旧版 this.$echarts 全局原型
    独立管理单个 ECharts 实例，支持 option 响应式更新和窗口 resize
  -->
  <div
    ref="chartRef"
    class="echarts-line-container"
    :style="containerStyle"
  />
</template>

<script setup lang="ts">
import { ref, computed, onMounted, onUnmounted, watch, nextTick, inject } from 'vue'
import * as echarts from 'echarts'
import type { EChartsOption, ECharts, SetOptionOpts } from 'echarts'
import { adaptiveChartRange } from '@/domain/chartRange'
import { alignedTimeAxis, isTimeWindowPatchable } from '@/domain/alignedTimeAxis'
import { detailTimeRangeKey, detailTimeSelectKey, normalizeSelectedRange, type DetailTimeRange } from '@/domain/detailTime'
import { scheduleRender } from '@/utils/renderScheduler'

// ---- Props 定义 ----
const props = withDefaults(defineProps<{
  option?: EChartsOption
  height?: number | string
  loading?: boolean
  theme?: string
  autoresize?: boolean
}>(), {
  option: () => ({}),
  height: 300,
  loading: false,
  theme: '',
  autoresize: true
})

// ---- Emits 定义 ----
const emit = defineEmits<{
  'chart-ready': [instance: ECharts]
  'chart-error': [error: Error]
}>()

// ---- 响应式状态 ----
const chartRef = ref<HTMLElement | null>(null)
const sharedTimeRange = inject(detailTimeRangeKey, undefined)
const selectTimeRange = inject(detailTimeSelectKey, undefined)
// 触屏上横向拖动承担页面滚动职责，仅在精确指针（鼠标/触控板）下启用滑选。
const precisePointer = typeof window === 'undefined' || typeof window.matchMedia !== 'function'
  ? true
  : window.matchMedia('(pointer: fine)').matches
const canSelectRange = Boolean(sharedTimeRange && selectTimeRange && precisePointer)

interface BrushAreaLike {
  coordRange?: unknown
  range?: unknown
}
interface BrushEndParams {
  areas?: BrushAreaLike[]
}

let chartInstance: ECharts | null = null
let optionTimerId: ReturnType<typeof setTimeout> | null = null
let resizeTimerId: ReturnType<typeof setTimeout> | null = null
let pointerPosition: { x: number; y: number } | null = null
// 本次 option 是否注入了 brush 组件；决定 takeGlobalCursor 是否有意义
let brushInjected = false
// brush 已在本实例生命周期内激活；避免每次数据刷新重复 dispatchAction
let brushActivated = false
// 实例当前的 time 轴是否可只补 min/max（无 custom series）；不可则时间窗变化需整图重建
let timeWindowPatchable = false

/** 只有 alignedTimeAxis 转成 time 轴的图才滑选，避免把非时间轴像素误换算成毫秒。 */
function isTimeAxis(option: EChartsOption): boolean {
  const axis = Array.isArray(option.xAxis) ? option.xAxis[0] : option.xAxis
  return axis?.type === 'time'
}

/** 注入常驻横向刷选配置；ECharts 不会凭声明自动启用，激活还需 setOption 后发 takeGlobalCursor。 */
function withTimeBrush(option: EChartsOption): EChartsOption {
  return {
    ...option,
    brush: {
      xAxisIndex: 0,
      brushMode: 'single',
      brushType: 'lineX',
      // 显式限定为横向选择：ECharts brush 预处理器在未声明 brush.toolbox 时
      // 会注入默认按钮 ['rect','polygon','keep','clear']，在图表右上角渲染
      // 矩形/圈选/保持/清除四个图标。此处只需时间轴滑选，故声明为 lineX。
      toolbox: ['lineX'],
      transformable: false,
      removeOnClick: true,
      brushStyle: { borderWidth: 1, color: 'rgba(64, 158, 255, 0.14)', borderColor: '#409eff' },
    },
    // 隐藏 toolbox：滑选已由 takeGlobalCursor 程序化激活，无需展示任何图标。
    toolbox: { show: false },
  }
}

function prepareOption(option: EChartsOption): EChartsOption {
  const adaptive = adaptiveChartRange(option)
  const aligned = sharedTimeRange ? alignedTimeAxis(adaptive, sharedTimeRange.value) : adaptive
  brushInjected = canSelectRange && isTimeAxis(aligned)
  timeWindowPatchable = Boolean(sharedTimeRange) && isTimeWindowPatchable(aligned)
  return brushInjected ? withTimeBrush(aligned) : aligned
}

// ---- 计算属性 ----
const containerStyle = computed(() => ({
  width: '100%',
  height: typeof props.height === 'number' ? `${props.height}px` : props.height
}))

// ---- 工具函数 ----

/** 默认关闭动画：轮询刷新时 setOption 会重放折线绘制动画，视觉上从前往后重绘一次；
 *  调用方可通过 option.animation 显式覆盖。 */
function withAnimationDefault(option: EChartsOption): EChartsOption {
  return { animation: false, ...option }
}

/** 检查 ECharts 实例是否存活（未被 dispose） */
function isChartAlive(): boolean {
  if (!chartInstance) return false
  try {
    return !chartInstance.isDisposed()
  } catch {
    return false
  }
}

// ---- 时间窗轻量更新 ----

/**
 * 仅滚动时间窗：只 merge xAxis min/max，不重建 series、不打断悬停 tooltip。
 * 轮询刷新时数据引用未变、仅 range 前进，走此路径避免每轮全量 series 重建。
 * 返回 false 表示当前实例不支持轻量补丁（custom series / 实例未就绪），调用方回退全量更新。
 */
function applyTimeWindow(range: DetailTimeRange): boolean {
  if (!timeWindowPatchable || !isChartAlive() || !chartInstance) return false
  chartInstance.setOption({ xAxis: { min: range[0], max: range[1] } })
  return true
}

// ---- 滑选时间范围 ----

function activateBrush(): void {
  if (!brushInjected || brushActivated || !isChartAlive() || !chartInstance) return
  chartInstance.dispatchAction({
    type: 'takeGlobalCursor',
    key: 'brush',
    brushOption: { brushType: 'lineX', brushMode: 'single' },
  })
  brushActivated = true
}

/** lineX 选区换算：优先用 coordRange（time 轴即毫秒，已按轴范围裁剪），缺失时按像素范围兜底。 */
function readAreaTimeRange(area: BrushAreaLike | undefined): DetailTimeRange | null {
  const coord = area?.coordRange
  if (Array.isArray(coord) && coord.length === 2 && coord.every(value => typeof value === 'number' && Number.isFinite(value))) {
    return [coord[0] as number, coord[1] as number]
  }
  const pixel = area?.range
  if (Array.isArray(pixel) && typeof pixel[0] === 'number' && typeof pixel[1] === 'number' && isChartAlive() && chartInstance) {
    const start = chartInstance.convertFromPixel({ xAxisIndex: 0 }, pixel[0])
    const end = chartInstance.convertFromPixel({ xAxisIndex: 0 }, pixel[1])
    if (typeof start === 'number' && typeof end === 'number' && Number.isFinite(start) && Number.isFinite(end)) {
      return [start, end]
    }
  }
  return null
}

function onBrushEnd(raw: unknown): void {
  const params = raw as BrushEndParams | undefined
  // 先同步清除选区再回调：回调会更新 range 触发轴切换，残留 cover 会遮挡 tooltip。
  if (isChartAlive() && chartInstance) chartInstance.dispatchAction({ type: 'brush', areas: [] })
  if (!brushInjected || !sharedTimeRange || !selectTimeRange) return
  const picked = readAreaTimeRange(params?.areas?.[0])
  if (!picked) return
  const normalized = normalizeSelectedRange(picked, sharedTimeRange.value)
  if (normalized) selectTimeRange(normalized)
}

function attachBrushSelection(chart: ECharts): void {
  if (!canSelectRange) return
  chart.on('brushEnd', onBrushEnd)
}

// ---- 核心方法 ----

/** 初始化 ECharts 实例 */
function initChart(): void {
  if (!chartRef.value) return

  try {
    chartInstance = echarts.init(chartRef.value, props.theme || undefined)
    chartInstance.getZr().on('mousemove', event => {
      pointerPosition = { x: event.offsetX, y: event.offsetY }
    })
    chartInstance.getZr().on('globalout', () => { pointerPosition = null })
    brushActivated = false
    timeWindowPatchable = false
    attachBrushSelection(chartInstance)
    if (props.option && Object.keys(props.option).length > 0) {
      chartInstance.setOption(prepareOption(withAnimationDefault(props.option)), { notMerge: true })
      activateBrush()
    }

    if (props.loading) {
      chartInstance.showLoading()
    }

    emit('chart-ready', chartInstance)
  } catch (error) {
    emit('chart-error', error as Error)
  }
}

/** 更新图表配置 */
function setOption(option: EChartsOption, opts?: SetOptionOpts): void {
  if (optionTimerId !== null) {
    clearTimeout(optionTimerId)
  }
  optionTimerId = setTimeout(() => {
    optionTimerId = null
    // 交给共享帧调度器：多图同时刷新时按帧预算摊开，避免同一帧集中重绘
    scheduleRender(() => {
      if (!isChartAlive()) {
        initChart()
      }
      if (isChartAlive() && chartInstance) {
        // 替换序列前丢弃旧索引；更新后按鼠标坐标重算，保留悬停提示。
        chartInstance.dispatchAction({ type: 'hideTip' })
        chartInstance.setOption(prepareOption(option), opts)
        activateBrush()
        if (pointerPosition) {
          chartInstance.dispatchAction({ type: 'showTip', ...pointerPosition })
        }
      }
    })
  }, 50)
}

/** 手动触发图表 resize */
function resize(): void {
  if (resizeTimerId !== null) {
    clearTimeout(resizeTimerId)
  }
  resizeTimerId = setTimeout(() => {
    resizeTimerId = null
    if (isChartAlive() && chartInstance) {
      chartInstance.resize()
    }
  }, 50)
}

/** 清空图表内容 */
function clear(): void {
  if (isChartAlive() && chartInstance) {
    chartInstance.clear()
  }
}

/** 显示加载动画 */
function showLoading(): void {
  if (isChartAlive() && chartInstance) {
    chartInstance.showLoading()
  }
}

/** 隐藏加载动画 */
function hideLoading(): void {
  if (isChartAlive() && chartInstance) {
    chartInstance.hideLoading()
  }
}

/** 销毁图表实例 */
function dispose(): void {
  if (chartInstance) {
    chartInstance.dispose()
    chartInstance = null
  }
  brushActivated = false
  timeWindowPatchable = false
}

/** 获取当前图表实例 */
function getInstance(): ECharts | null {
  return isChartAlive() ? chartInstance : null
}

// ---- 窗口 resize 处理 ----
let resizeHandler: (() => void) | null = null

function onWindowResize(): void {
  resize()
}

// ---- 容器尺寸观察 ----
// gridstack 拖拽/缩放只改变格子尺寸,不触发 window resize;
// 用 ResizeObserver 监听容器(rAF 防抖),让图表自适应格子宽高
let resizeObserver: ResizeObserver | null = null
let containerResizeRafId: number | null = null

function setupResizeObserver(): void {
  if (!chartRef.value || typeof ResizeObserver === 'undefined') return
  resizeObserver = new ResizeObserver(() => {
    // rAF 防抖:连续尺寸变化合并成一次 resize
    if (containerResizeRafId !== null) cancelAnimationFrame(containerResizeRafId)
    containerResizeRafId = requestAnimationFrame(() => {
      containerResizeRafId = null
      resize()
    })
  })
  resizeObserver.observe(chartRef.value)
}

// ---- 生命周期 ----

onMounted(() => {
  nextTick(() => {
    initChart()
    // 初始化后挂载容器观察,确保图表能响应格子尺寸变化
    setupResizeObserver()
  })

  if (props.autoresize) {
    resizeHandler = onWindowResize
    window.addEventListener('resize', resizeHandler)
  }
})

onUnmounted(() => {
  if (resizeHandler) {
    window.removeEventListener('resize', resizeHandler)
    resizeHandler = null
  }
  // 清理容器尺寸观察
  if (containerResizeRafId !== null) {
    cancelAnimationFrame(containerResizeRafId)
    containerResizeRafId = null
  }
  if (optionTimerId !== null) {
    clearTimeout(optionTimerId)
    optionTimerId = null
  }
  if (resizeTimerId !== null) {
    clearTimeout(resizeTimerId)
    resizeTimerId = null
  }
  if (resizeObserver) {
    resizeObserver.disconnect()
    resizeObserver = null
  }
  dispose()
})

// ---- 监听器 ----

// 监听 option / 时间窗变化 → 更新图表
watch(
  [() => props.option, () => sharedTimeRange?.value],
  ([newOption, newRange], [oldOption, oldRange]) => {
    if (!newOption || Object.keys(newOption).length === 0) return
    // 数据未变、仅时间窗滚动：轻量更新轴；custom series（热力图）与未就绪实例回退全量
    if (newOption === oldOption && newRange && newRange !== oldRange && applyTimeWindow(newRange)) return
    // 已有 50ms 防抖；同步准备替换后的序列，避免悬停 tooltip 读取尚未初始化的数据。
    setOption(withAnimationDefault(newOption), { notMerge: false, replaceMerge: ['series', 'xAxis'], lazyUpdate: false })
  },
  { deep: false }
)

// 监听 loading 状态变化 → 切换加载动画
watch(
  () => props.loading,
  (isLoading) => {
    if (isLoading) {
      showLoading()
    } else {
      hideLoading()
    }
  }
)

// 监听主题变化 → 重建实例
watch(
  () => props.theme,
  (newTheme) => {
    dispose()
    nextTick(() => {
      if (chartRef.value) {
        chartInstance = echarts.init(chartRef.value, newTheme || undefined)
        brushActivated = false
        timeWindowPatchable = false
        attachBrushSelection(chartInstance)
        if (props.option && Object.keys(props.option).length > 0) {
          setOption(props.option)
        }
      }
    })
  }
)

// ---- 暴露方法给父组件 ----
defineExpose({
  getInstance,
  setOption,
  resize,
  clear,
  showLoading,
  hideLoading,
  dispose
})
</script>

<style scoped>
.echarts-line-container {
  min-height: 200px;
  position: relative;
}
</style>
