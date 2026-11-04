/**
 * queryPlanner - 总览时序查询规划（纯函数，无副作用，可单测）。
 *
 * 职责（Spec 2026-11-04「面板定义/查询规划仅做必要渐进接缝」节）：从面板定义
 * （DEFAULT_OVERVIEW_DASHBOARD 的 line/stat/text 面板）推导时序请求组合与
 * panel.id → metric 绑定，去除 useClusterOverview 手工维护的第二份
 * TS_PANEL_KEYS/TS_PANEL_SPECS 列表。同 (collector, groupBy) 组合去重共享同一
 * 请求；不建立查询 DSL、不引入依赖；grid/title 等展示字段不参与规划。
 *
 * 非时序面板（distribution/jobtype/jobs 等）与非法 collector/groupBy（如 overview
 * 数据域面板的 collector 'overview'）被跳过，不猜测请求。
 */
import type { PanelConfig } from '@/api/joblens'

/** 时序请求组合（与 cluster_timeseries 参数约束对齐） */
export interface TsQueryRequest {
  collector: 'cpumem' | 'net' | 'gpu'
  groupBy: 'none' | 'host'
}

/** panel.id → (请求组合, metric 输出键) 绑定 */
export interface TsQueryBinding {
  key: string
  request: TsQueryRequest
  metric: string
}

/** 规划结果：requests 为去重后的请求组合；bindings 为全部 ts 面板的取数绑定 */
export interface TsQueryPlan {
  requests: TsQueryRequest[]
  bindings: TsQueryBinding[]
}

/** 复用 detail 的时序面板类型（与总览注册表 line/stat/text 一致） */
const TS_PANEL_TYPES = new Set<string>(['line', 'stat', 'text'])
const TS_COLLECTORS = new Set<string>(['cpumem', 'net', 'gpu'])
const TS_GROUP_BYS = new Set<string>(['none', 'host'])

/**
 * 从面板定义规划时序请求：保持面板数组序（首见组合先出），按
 * `${collector}|${groupBy}` 去重；同组合不同 metric 各自保留 binding
 * （六面板共享四请求的既有语义由面板定义本身表达）。
 */
export function planTimeseriesRequests(panels: PanelConfig[]): TsQueryPlan {
  const requests: TsQueryRequest[] = []
  const seenCombos = new Set<string>()
  const bindings: TsQueryBinding[] = []
  for (const panel of panels) {
    if (!TS_PANEL_TYPES.has(panel.type)) continue
    const collector = panel.metric.collector
    const rawGroupBy = panel.options?.['groupBy']
    const groupBy = typeof rawGroupBy === 'string' ? rawGroupBy : ''
    if (!TS_COLLECTORS.has(collector) || !TS_GROUP_BYS.has(groupBy)) continue
    const request: TsQueryRequest = {
      collector: collector as TsQueryRequest['collector'],
      groupBy: groupBy as TsQueryRequest['groupBy'],
    }
    const comboKey = `${request.collector}|${request.groupBy}`
    if (!seenCombos.has(comboKey)) {
      seenCombos.add(comboKey)
      requests.push(request)
    }
    bindings.push({ key: panel.id, request, metric: panel.metric.output })
  }
  return { requests, bindings }
}
