/**
 * useDashboardConfig - 作业详情看板配置加载 + 轮询 section 反推。
 *
 * 从后端加载 dashboard 配置（失败降级 DEFAULT_DASHBOARD）与采集器 → section 映射，
 * 提供 getPollSections() 从当前配置反推需轮询的 sections（后端不可达时用 fallback 容错）。
 * 管理 activeTabId（配置变化时重置到第一个 tab）。
 */
import { ref, watch } from 'vue'
import { getDashboard, getCollectors } from '@/api/joblens'
import type { DashboardConfigV2 } from '@/api/joblens'
import { DEFAULT_DASHBOARD } from '../components/defaultDashboard'
import { normalizeDashboardConfig } from '../components/dashboardMigrate'

// collectorSectionMap 为空(getCollectors 失败)时的 fallback 映射，与默认 config 一致，
// 确保 getPollSections 在采集器元数据缺失时仍能反推 sections，避免功能失效。
const FALLBACK_COLLECTOR_SECTIONS: Record<string, string> = {
  cpumem: 'resources',
  new_io_usage: 'fileio',
  net: 'network',
  gpu: 'gpu',
  fs_metadata: 'fsmetadata',
}

export function useDashboardConfig() {
  const dashboardConfig = ref<DashboardConfigV2>(DEFAULT_DASHBOARD)
  const activeTabId = ref(dashboardConfig.value.tabs[0]?.id ?? '')
  const collectorSectionMap = new Map<string, string>()

  // dashboardConfig 变化后，若 activeTabId 不在新 tabs 内则重置为第一个
  watch(
    () => dashboardConfig.value,
    (newConfig) => {
      const exists = newConfig.tabs.some(t => t.id === activeTabId.value)
      if (!exists) {
        activeTabId.value = newConfig.tabs[0]?.id ?? ''
      }
    },
  )

  async function loadDashboardConfig() {
    try {
      const row = await getDashboard('job-detail-default')
      if (row?.config) {
        try {
          dashboardConfig.value = normalizeDashboardConfig(JSON.parse(row.config))
        } catch {
          // 解析失败用默认配置
        }
      }
    } catch {
      // 404 或其他错误用默认配置
    }

    try {
      const collectors = await getCollectors()
      for (const c of collectors) {
        collectorSectionMap.set(c.id, c.section)
      }
    } catch {
      // 静默处理，getPollSections() 退化用 fallback 映射
    }
  }

  /** 采集器 → section 反查（registry 缺失时退化为 fallback 映射）。 */
  function sectionOf(collector: string): string | undefined {
    return collectorSectionMap.get(collector) ?? FALLBACK_COLLECTOR_SECTIONS[collector]
  }

  /** 从 dashboardConfig 反推需要轮询的 sections */
  function getPollSections(): string[] {
    const sections = new Set<string>()
    for (const tab of dashboardConfig.value.tabs) {
      if (tab.id !== activeTabId.value) continue
      for (const panel of tab.panels) {
        const section = sectionOf(panel.metric.collector)
        if (section) sections.add(section)
      }
    }
    return [...sections]
  }

  /** 当前 tab 的 output → section 映射（供 v2 图级请求组装 outputs 字段）。 */
  function getActiveTabOutputSections(): Record<string, string> {
    const tab = dashboardConfig.value.tabs.find(candidate => candidate.id === activeTabId.value)
    const map: Record<string, string> = {}
    for (const panel of tab?.panels ?? []) {
      const section = sectionOf(panel.metric.collector)
      if (section) map[panel.metric.output] = section
    }
    return map
  }

  return { dashboardConfig, activeTabId, loadDashboardConfig, getPollSections, getActiveTabOutputSections }
}
