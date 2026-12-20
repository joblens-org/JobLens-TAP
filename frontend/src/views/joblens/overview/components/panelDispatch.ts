/**
 * panelDispatch - 总览面板数据分发（纯函数，无 .vue 依赖，可单测）。
 *
 * 职责：给定 PanelConfig 与总览页数据上下文，产出子组件 props——
 * - line/stat/text：ts 面板按 panel.id 取 PanelData（{timestamp, value} 原样透传，
 *   与 detail LinePanel/StatPanel 的 sectionData 契约一致）；
 * - distribution/jobtype：按 metric.output 取 cluster_overview 的 NameCount[]；
 *   by_group 在新响应（组维度元数据存在）下改传所选维度的 GroupDistribution
 *   （Task2：图表与表格共用同一所选维度），旧响应保持 by_group（legacy 标注）；
 * - jobs：整份 running_jobs_live 行数组 + 所选组维度（表格列标题/值语义一致）。
 * 面板 type → 渲染组件的映射见 panelRegistry.ts（静态引入 .vue，本文件保持可测）。
 * 面板能力判定只看 panel.type/metric.output，不硬编码 panel.id。
 */
import type { ClusterOverview, GroupDimensionId, JobLiveRow, PanelConfig } from '@/api/joblens'
import {
  isLegacyGroupOverview,
  selectedGroupDistribution,
} from '../groupDimensions'
import type { PanelData } from '../composables/useClusterOverview'

/** 总览页数据上下文：useClusterOverview 返回的数据原样组装 */
export interface OverviewDataContext {
  overview: ClusterOverview | null
  live: JobLiveRow[]
  /** running_jobs_live 是否已成功拉取过至少一次：空数组在 false 时是"未加载"而非"无作业" */
  liveLoaded: boolean
  ts: Record<string, PanelData>
  /** 当前生效组维度（Task2）：用户选择/后端 default 的交集；旧响应/未加载为 null */
  groupDimension: GroupDimensionId | null
  /** 是否已选集群（「在作业列表中查看」入口在未选集群时禁用） */
  hasCluster: boolean
  /** 当前逻辑集群名（R3：作业 ID 跳详情页需要 cluster_name 参数） */
  clusterName: string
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

/** 组维度分布面板的 capability 判定：类型 + 数据域输出键（不硬编码 panel.id） */
export function isGroupDimensionPanel(panel: PanelConfig): boolean {
  return panel.type === 'distribution' && panel.metric.output === 'by_group'
}

/** jobs 表面板的「在作业列表中查看」入口 capability（类型决定，不硬编码 panel.id） */
export function isJobsEntryPanel(panel: PanelConfig): boolean {
  return panel.type === 'jobs'
}

/** 旧响应下 jobs 表列标题的 legacy 标注（Spec：必须标为「组（旧版兼容）」） */
export const LEGACY_GROUP_COLUMN_LABEL = '组（旧版兼容）'

/** 组维度元数据存在但无可用维度的显式空态文案（fix1 F2：不用旧 by_group 冒充） */
export const GROUP_DIMENSION_UNAVAILABLE_TEXT = '组维度元数据不可用'

/**
 * 响应是否携带组维度元数据（group_dimensions 非空）。
 * true 时组分布面板完全自管理（图表 / 自带语义空态 + 计数说明），不走卡片级空分支，
 * 也不回落旧 by_group（fix1 P1/F2：items 空与异常元数据都不是 legacy）。
 */
export function hasGroupDimensionMetadata(overview: ClusterOverview | null): boolean {
  return (overview?.group_dimensions?.length ?? 0) > 0
}

/** 面板 → 子组件 props；未知 type（detail 专用面板）返回 undefined */
export function resolveOverviewPanelProps(
  panel: PanelConfig,
  context: OverviewDataContext,
): Record<string, unknown> | undefined {
  if (TS_PANEL_TYPES.has(panel.type)) {
    // ts 面板 id 与面板定义一致，缺数据时 undefined 由子面板自行兜底空态
    return { panel, sectionData: context.ts[panel.id] }
  }
  if (panel.type === 'distribution' || panel.type === 'jobtype') {
    const output = panel.metric.output
    // 组维度面板（by_group）在带元数据的响应下完全自管理：
    // - 有生效维度 → distribution 数据面 + 面板空态文案（items 空时说明行不丢，fix1 P1）
    // - 元数据存在但无可用维度 → 显式「不可用」空态，不冒充 legacy（fix1 F2）
    // 旧响应（无元数据）与其它分布域照旧读 by_* NameCount[]
    if (isGroupDimensionPanel(panel) && hasGroupDimensionMetadata(context.overview)) {
      const distribution = selectedGroupDistribution(context.overview, context.groupDimension)
      if (distribution) return { distribution, emptyText: overviewPanelEmptyText(panel, context) }
      return { distribution: null, emptyText: GROUP_DIMENSION_UNAVAILABLE_TEXT }
    }
    // 未知 output 无对应数据域，不猜测来源；overview 未加载（null）同样得到 undefined
    const data = DISTRIBUTION_OUTPUT_KEYS.has(output)
      ? context.overview?.[output as keyof Pick<ClusterOverview, 'by_job_type' | 'by_host' | 'by_group'>]
      : undefined
    return { data }
  }
  if (panel.type === 'jobs') {
    // 表格列标题与值共用所选维度语义：新模式取维度 label；旧响应明确 legacy；
    // 未加载为 null（中性 Group 表头，不伪称 legacy）；元数据存在但无可用维度
    // （fix1 F2 态，final-fix I-1）显式「不可用」标注 + groupUnavailable——行值渲染
    // '—'，不静默回退旧 group 与新元数据混合（review I-1/parent 复现缺口）
    const distribution = selectedGroupDistribution(context.overview, context.groupDimension)
    const groupUnavailable = !distribution && hasGroupDimensionMetadata(context.overview)
    return {
      rows: context.live,
      groupDimension: context.groupDimension,
      groupLabel: distribution
        ? distribution.label
        : (isLegacyGroupOverview(context.overview)
          ? LEGACY_GROUP_COLUMN_LABEL
          : (groupUnavailable ? GROUP_DIMENSION_UNAVAILABLE_TEXT : null)),
      groupUnavailable,
      clusterName: context.clusterName,
    }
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
 * （文案见 overviewPanelEmptyText），不把空数据交给图表渲染成 0..1 假空坐标。
 * - ts：数据缺失 / 空时间轴 / 所有序列全 null → 空；
 * - distribution/jobtype：分布缺失或空数组 → 空；
 *   组维度面板例外（fix1 P1/F2）：响应携带元数据时面板完全自管理——items 空
 *   渲染自带语义空态且计数说明不丢，异常元数据渲染显式「不可用」，
 *   均不算卡片级 empty（返回 false）；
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
    if (isGroupDimensionPanel(panel) && hasGroupDimensionMetadata(context.overview)) return false
    const output = panel.metric.output
    if (!DISTRIBUTION_OUTPUT_KEYS.has(output)) return true
    const data = context.overview?.[output as keyof Pick<ClusterOverview, 'by_job_type' | 'by_host' | 'by_group'>]
    return (data?.length ?? 0) === 0
  }
  return false
}

/**
 * 面板空态文案（Task2）：无 RUNNING 作业与「有 RUNNING 但全缺所选组字段」使用
 * 不同文案（文字自明，不靠颜色）；其余面板维持「暂无数据」。
 * 仅在 isOverviewPanelEmpty=true 时被宿主消费。
 */
export function overviewPanelEmptyText(panel: PanelConfig, context: OverviewDataContext): string {
  if (isGroupDimensionPanel(panel)) {
    const distribution = selectedGroupDistribution(context.overview, context.groupDimension)
    if (distribution) {
      if (distribution.total === 0) return '暂无运行中作业'
      if (distribution.covered_count === 0) return '运行中作业均未携带该维度字段'
    }
  }
  return '暂无数据'
}

/**
 * 面板卡片标题（Task2）：组维度分布面板的标题共用所选维度（label+源字段）；
 * 旧响应标「旧版兼容」，不得伪称某种新维度；其余面板原标题。
 */
export function overviewPanelTitle(panel: PanelConfig, context: OverviewDataContext): string {
  if (isGroupDimensionPanel(panel)) {
    const distribution = selectedGroupDistribution(context.overview, context.groupDimension)
    if (distribution) return `${panel.title} · ${distribution.label}（${distribution.source}）`
    if (isLegacyGroupOverview(context.overview)) return `${panel.title}（旧版兼容）`
  }
  return panel.title
}
