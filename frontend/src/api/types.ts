/**
 * JobLens API 类型定义（接口与响应契约）。
 * 从 joblens.ts 拆出，供 api/ 各域模块与消费组件共享。
 */

/** 后端统一响应 envelope */
export interface ApiEnvelope<T> {
  status: string
  msg: string
  data: T
}

export interface HealthResponse {
  status: string
  version?: string
  timestamp?: string
}

export interface JoblensService {
  service_name: string
  status: string
  endpoint?: string
  description?: string
}

export interface ClusterInfo {
  cluster_name: string
  display_name?: string
  status?: string
  description?: string
}

/**
 * GET /joblens/query_clusters 行（后端 viz/jobs/service.go ClusterInfo 真实序列化键：
 * name/display_name/type/tags，无 cluster_name 键）。展示形状 ClusterInfo 由
 * normalizeClusters（views/joblens/overview/useOverviewPage）真实转换得到，禁止强转。
 */
export interface ClusterListRow {
  name: string
  display_name: string
  type: string
  tags: string[]
}

export interface HtcJob {
  jobId: string
  clusterName?: string
  owner?: string
  jobStatus?: string
  jobName?: string
  submitTime?: string
  startTime?: string
  endTime?: string
  [key: string]: any
}

export interface HtcJobQuery {
  cluster_name: string
  page?: number
  limit?: number
  target_username?: string
  user_groups?: string[]
  /** 排序字段：jobId/jobSubmitTime/jobStartTime/jobStatus/owner/HepJob_RealGroup/HepJob_JobType */
  sort_by?: string
  /** 排序方向 */
  sort_order?: 'asc' | 'desc'
  /** 按状态筛选：RUNNING/IDLE/HOLDING/OTHER */
  status?: string
  /** 按服务节点短主机名筛选 */
  service_node?: string
  /** 按 JobID 子串模糊搜索 */
  job_id?: string
  /** 按 WorkNode 子串模糊搜索 */
  work_node?: string
  /** 提交时间区间起点：带时区 ISO8601；旧裸字符串按 UTC+8 */
  submit_time_start?: string
  /** 提交时间区间终点：带时区 ISO8601；旧裸字符串按 UTC+8 */
  submit_time_end?: string
  /** 开始时间区间起点：带时区 ISO8601；旧裸字符串按 UTC+8 */
  start_time_start?: string
  /** 开始时间区间终点：带时区 ISO8601；旧裸字符串按 UTC+8 */
  start_time_end?: string
  /** 跳过缓存强制刷新 */
  force_refresh?: boolean
}

export interface JobStats {
  total: number
  running: number
  idle: number
  holding: number
  completed: number
  other: number
}

export interface HtcJobPage {
  joblist: HtcJob[]
  total: number
  stats: JobStats
  partial?: boolean
}

export interface UserGroupQuery {
  cluster_name: string
  target_username?: string
}

export interface UserGroupInfo {
  group_name: string
  members?: string[]
  [key: string]: any
}

export interface JobOptData {
  cluster_name: string
  jobId: string
  target_username?: string
  user_groups?: string[]
}

export interface JobOptResponse {
  success: boolean
  message?: string
  [key: string]: any
}

export interface JobExistData {
  jobId: string
  cluster_name: string
  target_username?: string
  user_groups?: string[]
}

export interface JobExistResponse {
  exists: boolean
  jobInfo?: HtcJob
  [key: string]: any
}

export interface JobMonitorDataQuery {
  /** 必填: 作业 ID */
  jobId: string
  /** 必填: 开始时间 (ISO 8601) */
  start_time: string
  /** 可选: 结束时间 (ISO 8601) */
  end_time?: string
  /** 可选: 集群名称 */
  cluster_name?: string
  /** 可选: 管理员代理查询的目标用户 */
  target_username?: string
  /** 可选: 用户组列表 */
  user_groups?: string[]
  /** 可选: 数据分段 (新增字段，当前 UI 不主动使用) */
  sections?: string[]
  /** 可选: 采样间隔 (新增字段，当前 UI 不主动使用) */
  interval?: number
  /** 可选: 起始时间 (新增字段，当前 UI 不主动使用) */
  since?: string
  /** 可选: 分页游标 (新增字段，当前 UI 不主动使用) */
  cursor?: string
  /** 可选: 分页大小 (新增字段，当前 UI 不主动使用) */
  limit?: number
}

export interface JobMonitorDataResponse {
  jobId: string
  data: any[]
  [key: string]: any
}

export interface JobIsMonitoredData {
  jobId: string
  cluster_name?: string
  target_username?: string
  user_groups?: string[]
}

export interface JobIsMonitoredResponse {
  status: string
  msg: string
  data?: {
    is_monitoring: boolean
    time_diff: number | null
    first_seen?: string | null
    last_seen?: string | null
    observed_hosts?: string[]
  }
}

/** 批量监视状态查询（joblist 页专用，不查 ES，is_monitoring 取调度器授权结果） */
export interface JobsAreMonitoringData {
  cluster_name?: string
  target_username?: string
  jobs: Array<{
    jobId: string
    user_groups?: string[]
  }>
}

export interface JobMonitorStatus {
  is_monitoring: boolean
  /** true 表示调度器查询失败（展示失败态，与「不可监视」区分） */
  _error?: boolean
}

export interface JobsAreMonitoringResponse {
  status: string
  msg: string
  data?: {
    statuses?: Record<string, JobMonitorStatus>
  }
}

export interface MonitorRecordData {
  jobInfo: Record<string, any>
  cluster_name: string
  tgt_username?: string
  user_groups?: string[]
}

export interface MonitorRecordResponse {
  success: boolean
  record_id?: string
  [key: string]: any
}

export interface UserMonitorRecordQuery {
  tgt_username?: string
  user_groups?: string[]
}

export interface UserMonitorRecord {
  id: number
  jobId: string
  cluster_name?: string
  created_at?: string
  note: string
  archived: boolean
  [key: string]: any
}

export interface JobRecordQuery {
  job_id: string
  cluster_name: string
  user_groups?: string[]
}

export interface JobRecordResponse {
  is_recorded: boolean
  record_id?: string
  [key: string]: any
}

export interface CollectorOutput {
  /** job_* 输出键 */
  key: string
  /** 展示名 */
  name: string
  unit: 'percent' | 'bytes' | 'bytes_per_sec' | 'count'
  chart: 'line'
}

export interface CollectorMeta {
  /** 注册表键,如 "cpumem" */
  id: string
  trigger: string
  metric: string
  section: string
  outputs: CollectorOutput[]
}

export interface PanelGrid {
  x: number
  y: number
  w: number
  h: number
}

export interface PanelConfig {
  id: string
  /** detail 页八类 + 总览页三类（distribution/jobtype/jobs，overview panelRegistry 分发） */
  type: 'line' | 'stat' | 'table' | 'text' | 'gpu' | 'fileio' | 'ioheat' | 'fsmeta'
    | 'distribution' | 'jobtype' | 'jobs'
  title: string
  grid: PanelGrid
  metric: { collector: string; output: string }
  options?: Record<string, unknown>
}

export interface DashboardConfig {
  version: number
  panels: PanelConfig[]
}

export interface DashboardTab {
  id: string
  label: string
  panels: PanelConfig[]
}

export interface DashboardConfigV2 {
  ioPanelVersion?: number
  /** 版本号,固定为 2 */
  version: number
  tabs: DashboardTab[]
}

export interface DashboardRow {
  id: number
  uid: string
  title: string
  /** JSON 字符串,前端解析后为 DashboardConfig */
  config: string
  owner: string
  is_public: boolean
  version: number
  created_at: string
  updated_at: string
}

// ---- 集群总览三端点（方案 v4.1 Task 6；键契约与后端真实序列化同源，
// 参考 backend/internal/vizapi/jobs.go 与 jobs_test.go/jobs_ts_test.go）----

/** 分布桶：name/count 计数对（top20，count 降序、同数 name 升序） */
export interface NameCount { name: string; count: number }

/**
 * 组维度 id（Task1 后端固定五值，docs/contracts/http-api.md #47；
 * 维度集合由 cluster_overview.scheduler_type 决定：Condor 前两值 / Slurm 后三值）
 */
export type GroupDimensionId =
  | 'condor_real_group'
  | 'condor_acct_group'
  | 'slurm_account'
  | 'slurm_unix_group'
  | 'slurm_unix_gid'

/**
 * cluster_overview group_dimensions[] 元素：单维度分布。
 * items 仅 RUNNING、count 降序/name 升序、Top20；计数等式
 * sum(items)+other_count+missing_count=total（total 为范围内 RUNNING 行数，
 * covered_count 为全桶非空行数，不是 Top20 之和）。
 */
export interface GroupDistribution {
  id: GroupDimensionId
  label: string
  /** 源字段名（HepJob_RealGroup/AcctGroup/group_name/account/group_id），选择器展示用 */
  source: string
  items: NameCount[]
  total: number
  covered_count: number
  missing_count: number
  other_count: number
}

/**
 * running_jobs_live 行 / admin 作业内嵌的 scheduler_groups 元数据（Task1，
 * 仅展示用，不参与可见性/身份/tag 路由）。旧后端行无此键；GID 为可选非负整数，
 * 0 有效（键在值为 0），缺失/非法键缺席（undefined）。
 */
export interface SchedulerGroupMetadata {
  scheduler: string
  condor_real_group?: string
  condor_acct_group?: string
  slurm_account?: string
  slurm_group_name?: string
  slurm_group_id?: number
}

/** GET /joblens/cluster_overview 数据体：授权范围快照统计与三个 top20 分布 */
export interface ClusterOverview {
  total: number
  stats: { total: number; running: number; idle: number; holding: number; completed: number; other: number }
  by_job_type: NameCount[]; by_host: NameCount[]; by_group: NameCount[]
  /** 调度器类型（condor/slurm）：group_dimensions 的维度集合由它决定（空队列同样返回） */
  scheduler_type?: string
  /** 后端按整张授权快照选择的默认维度（前端默认选中值，不从 live 行推断） */
  default_group_dimension?: GroupDimensionId
  /** 该调度器全部维度分布（Condor 两维/Slurm 三维）；旧后端响应无此键（legacy 展示） */
  group_dimensions?: GroupDistribution[]
  /** 来源部分失败/截断时输出 true（omitempty：完整快照无此键）。true 时 total/stats
   * 为不完整口径，消费方不得当成功全量统计（host 预算规划按快照不可用处理） */
  partial?: boolean
}

/** GET /joblens/running_jobs_live 响应行：调度器基础字段 + 实时样本内联；
 * 无样本 RUNNING 行 live 字段零值、两采样时间为空串（后端无 omitempty，键恒返回） */
export interface JobLiveRow {
  job_id: string; cluster_tag: string; owner?: string; job_type?: string; group?: string; host?: string
  job_start_time?: string
  cpu_percent: number; mem_mb: number; connections: number; pid: string
  cpu_sample_time: string; net_sample_time: string
  /** 申请内存（MiB，Condor RequestMemory；>0 才出现，缺失=未上报）。2026-11 R2 */
  mem_request_mb?: number
  /** 峰值内存（MiB，自作业开始 max(mem_rss_kb)，与最新样本取 max；查询失败/无样本缺席） */
  mem_peak_mb?: number
  /** Task1 组元数据（展示专用）；旧后端行键缺席（legacy 行），不参与任何回退 */
  scheduler_groups?: SchedulerGroupMetadata
}

/** GET /joblens/cluster_timeseries 数据体：metrics[metric][seriesKey] 值序列；
 * seriesKey：none=total / host=hostname / job=tag|jobid；null=该桶无样本（断线），非实测零 */
export interface ClusterTimeseries {
  timestamps: string[]
  metrics: Record<string, Record<string, (number | null)[]>>
}

/** live 行复合键 (cluster_tag, job_id)：与后端 join 键同源，禁止拆成独立维度
 * （双 tag 同 jobid 是两个不同作业，map 键必须按配对合并） */
export function jobKey(row: Pick<JobLiveRow, 'cluster_tag' | 'job_id'>): string {
  return JSON.stringify([row.cluster_tag, row.job_id])
}
