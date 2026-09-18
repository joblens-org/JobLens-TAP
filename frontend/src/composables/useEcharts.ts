/**
 * useEcharts() — ECharts 实例管理 composable
 *
 * 管理页面中所有 ECharts 实例的创建、更新和销毁。
 * 自动处理窗口 resize 事件，统一调整所有图表大小。
 *
 * 使用 import * as echarts from 'echarts'，不使用 this.$echarts。
 *
 * 使用方式:
 *   const { initChart, updateChart, disposeChart, resizeAll } = useEcharts()
 *   const chart = initChart(domRef.value, options)
 */

import * as echarts from 'echarts'
import type { ECharts, EChartsOption } from 'echarts'
import { onUnmounted } from 'vue'

/** ECharts 实例注册表: DOM 元素 → ECharts 实例 */
const chartInstances = new Map<HTMLElement, ECharts>()

/** resize 事件处理函数引用（用于清理） */
let resizeHandler: (() => void) | null = null

/** 是否已注册全局 resize 监听 */
let resizeRegistered = false

/**
 * 注册全局 window resize 监听
 * 使用防抖避免频繁触发
 */
function registerResize(): void {
  if (resizeRegistered) return
  resizeRegistered = true

  let resizeTimer: ReturnType<typeof setTimeout> | null = null

  resizeHandler = () => {
    if (resizeTimer) clearTimeout(resizeTimer)
    resizeTimer = setTimeout(() => {
      resizeAll()
    }, 100)
  }

  window.addEventListener('resize', resizeHandler)
}

/**
 * 注销全局 window resize 监听
 * 仅在最后一个图表实例被销毁时调用
 */
export function unregisterResize(): void {
  if (resizeHandler) {
    window.removeEventListener('resize', resizeHandler)
    resizeHandler = null
  }
  resizeRegistered = false
}

/**
 * 调整所有已注册图表实例大小
 */
function resizeAll(): void {
  chartInstances.forEach(instance => {
    try {
      instance.resize()
    } catch {
      // 实例可能已被销毁但未从 Map 移除
    }
  })
}

/**
 * ECharts 实例管理 composable
 *
 * 提供图表的创建、更新、销毁等生命周期管理。
 * 组件卸载时自动销毁该组件内创建的图表实例。
 */
export function useEcharts() {
  /** 当前组件内创建的 ECharts 实例列表（用于组件卸载时清理） */
  const localInstances: ECharts[] = []

  // 注册全局 resize 监听
  registerResize()

  // 组件卸载时清理本地实例
  onUnmounted(() => {
    localInstances.forEach(instance => {
      const dom = instance.getDom() as HTMLElement
      chartInstances.delete(dom)
      instance.dispose()
    })
    localInstances.length = 0
  })

  /**
   * 初始化 ECharts 实例
   *
   * 在指定 DOM 元素上创建新的 ECharts 实例并设置选项。
   * 如果该 DOM 元素上已存在实例，则先销毁旧实例。
   *
   * @param dom - 图表容器 DOM 元素
   * @param options - ECharts 配置选项
   * @param theme - 可选主题名称
   * @returns ECharts 实例
   */
  function initChart(
    dom: HTMLElement,
    options: EChartsOption,
    theme?: string
  ): ECharts {
    // 如果该 DOM 上已有实例，先销毁
    const existing = chartInstances.get(dom)
    if (existing) {
      existing.dispose()
      chartInstances.delete(dom)
    }

    // 创建新实例
    const instance = echarts.init(dom, theme)
    instance.setOption(options)

    // 注册到全局 Map
    chartInstances.set(dom, instance)
    localInstances.push(instance)

    return instance
  }

  /**
   * 更新已有 ECharts 实例的配置
   *
   * @param dom - 图表容器 DOM 元素
   * @param options - 新的 ECharts 配置选项
   * @param notMerge - 是否不合并配置（默认 false，合并模式）
   * @returns 更新后的 ECharts 实例，或 null（如果实例不存在）
   */
  function updateChart(
    dom: HTMLElement,
    options: EChartsOption,
    notMerge: boolean = false
  ): ECharts | null {
    const instance = chartInstances.get(dom)
    if (!instance) {
      console.warn('[ECharts] Chart instance not found, please call initChart() first')
      return null
    }

    instance.setOption(options, { notMerge })
    return instance
  }

  /**
   * 销毁指定 ECharts 实例
   *
   * @param dom - 图表容器 DOM 元素
   */
  function disposeChart(dom: HTMLElement): void {
    const instance = chartInstances.get(dom)
    if (instance) {
      instance.dispose()
      chartInstances.delete(dom)

      // 从本地列表移除
      const idx = localInstances.indexOf(instance)
      if (idx !== -1) {
        localInstances.splice(idx, 1)
      }
    }
  }

  /**
   * 销毁所有已注册的 ECharts 实例
   */
  function disposeAll(): void {
    chartInstances.forEach(instance => {
      instance.dispose()
    })
    chartInstances.clear()
    localInstances.length = 0
  }

  /**
   * 获取已注册的 ECharts 实例
   *
   * @param dom - 图表容器 DOM 元素
   * @returns ECharts 实例或 null
   */
  function getChart(dom: HTMLElement): ECharts | null {
    return chartInstances.get(dom) ?? null
  }

  /**
   * 获取当前管理的实例数量
   */
  function getChartCount(): number {
    return chartInstances.size
  }

  return {
    initChart,
    updateChart,
    disposeChart,
    disposeAll,
    resizeAll,
    getChart,
    getChartCount,
  }
}

export { resizeAll }