/**
 * panelDispatch - 总览面板数据分发（纯函数，无 .vue 依赖，可单测）。
 *
 * 职责：给定 PanelConfig 与总览页数据上下文，产出子组件 props——
 * - line/stat/text：ts 面板按 panel.id 取 PanelData（{timestamp, value} 原样透传，
 *   与 detail LinePanel/StatPanel 的 sectionData 契约一致）；
 * - distribution/jobtype：按 metric.output 取 cluster_overview 的 NameCount[]；
 * - jobs：整份 running_jobs_live 行数组。
 * 面板 type → 渲染组件的映射见 panelRegistry.ts（静态引入 .vue，本文件保持可测）。
 */
import type { ClusterOverview, JobLiveRow, PanelConfig } from '@/api/joblens'
import type { PanelData } from '../composables/useClusterOverview'

/** 总览页数据上下文：useClusterOverview 返回的数据原样组装 */
export interface OverviewDataContext {
  overview: ClusterOverview | null
  live: JobLiveRow[]
  /** running_jobs_live 是否已成功拉取过至少一次：空数组在 false 时是"未加载"而非"无作业" */
  liveLoaded: boolean
  ts: Record<string, PanelData>
}

/** 总览注册表覆盖的面板类型（与 panelRegistry 键保持一致） */
export const OVERVIEW_PANEL_TYPES = [
  'line',
  'stat',
  'text',
  'distribution',
  'jobtype',
  'jobs',
] as const satisfies readonly PanelConfig['type'][]

const TS_PANEL_TYPES = new Set<string>(['line', 'stat', 'text'])
const DISTRIBUTION_OUTPUT_KEYS = new Set<string>(['by_job_type', 'by_host', 'by_group'])

/** 面板 → 子组件 props；未知 type（detail 专用面板）返回 undefined */
export function resolveOverviewPanelProps(
  panel: PanelConfig,
  context: OverviewDataContext,
): Record<string, unknown> | undefined {
  if (TS_PANEL_TYPES.has(panel.type)) {
    // ts 面板 id 与 TS_PANEL_KEYS 一致，缺数据时 undefined 由子面板自行兜底空态
    return { panel, sectionData: context.ts[panel.id] }
  }
  if (panel.type === 'distribution' || panel.type === 'jobtype') {
    const output = panel.metric.output
    // 未知 output 无对应数据域，不猜测来源；overview 未加载（null）同样得到 undefined
    const data = DISTRIBUTION_OUTPUT_KEYS.has(output)
      ? context.overview?.[output as keyof Pick<ClusterOverview, 'by_job_type' | 'by_host' | 'by_group'>]
      : undefined
    return { data }
  }
  if (panel.type === 'jobs') {
    return { rows: context.live }
  }
  return undefined
}

/** loading 且该面板数据域尚未到位 → 宿主渲染骨架，避免首屏闪现"暂无数据" */
export function isOverviewPanelPending(
  panel: PanelConfig,
  context: OverviewDataContext,
  loading: boolean,
): boolean {
  if (!loading) return false
  if (TS_PANEL_TYPES.has(panel.type)) return context.ts[panel.id] === undefined
  if (panel.type === 'distribution' || panel.type === 'jobtype') return context.overview === null
  // jobs：空数组二义（真无作业 vs 未加载），以 liveLoaded 区分——
  // 首拉失败后 loading=false、live 仍 []，不再渲染"暂无运行中作业"假空态
  if (panel.type === 'jobs') return loading && !context.liveLoaded
  return false
}

/** ts 序列是否存在至少一个非 null 样本（null 桶是断线，不是空面板） */
function hasSeriesSamples(value: PanelData['value']): boolean {
  if (Array.isArray(value)) return value.some(item => item !== null)
  return Object.values(value).some(series => series.some(item => item !== null))
}

/**
 * 面板数据域是否"真实无样本"（非 loading 的 empty 语义）：宿主据此渲染语义空态
 * （'暂无数据'），不把空数据交给图表渲染成 0..1 假空坐标（GPU 无采集数据的合法空）。
 * - ts：数据缺失 / 空时间轴 / 所有序列全 null → 空；
 * - distribution/jobtype：分布缺失或空数组 → 空；
 * - jobs：不走面板级空态（表格自带"暂无运行中作业"文案，列头仍可见）。
 * loading 未到位的"未加载"语义由 isOverviewPanelPending 承载，本函数不做 loading 判断。
 */
export function isOverviewPanelEmpty(
  panel: PanelConfig,
  context: OverviewDataContext,
): boolean {
  if (TS_PANEL_TYPES.has(panel.type)) {
    const data = context.ts[panel.id]
    if (data === undefined) return true
    return data.timestamp.length === 0 || !hasSeriesSamples(data.value)
  }
  if (panel.type === 'distribution' || panel.type === 'jobtype') {
    const output = panel.metric.output
    if (!DISTRIBUTION_OUTPUT_KEYS.has(output)) return true
    const data = context.overview?.[output as keyof Pick<ClusterOverview, 'by_job_type' | 'by_host' | 'by_group'>]
    return (data?.length ?? 0) === 0
  }
  return false
}
