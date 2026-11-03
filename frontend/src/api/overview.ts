/**
 * 集群总览三端点 API：cluster_overview / running_jobs_live / cluster_timeseries
 * （方案 v4.1 Task 6）。错误契约 401/400/404/502 由 apiClient 响应拦截器
 * 归一为旧 envelope（normalizeError），本层只做参数序列化与 data 解包。
 */
import apiClient from './index'
import { unwrapData } from './_envelope'
import type { ClusterOverview, ClusterTimeseries, JobLiveRow } from './types'

/** running_jobs_live 数据体：jobs 恒非 nil（后端空态序列化为 []） */
interface RunningJobsLiveData {
  jobs: JobLiveRow[]
}

/** cluster_timeseries 查询参数（前端 camelCase → 查询串 snake_case） */
export interface ClusterTimeseriesParams {
  clusterName: string
  collector: 'cpumem' | 'net' | 'gpu'
  groupBy: 'none' | 'job' | 'host'
  from: string
  to: string
  /** Go duration 字符串，如 "60s"/"5m"；缺省 60s（后端缺省） */
  interval?: string
  /** 1-50；缺省 20（后端缺省）；none 模式忽略 */
  topN?: number
}

/** 集群总览快照：授权范围内的 total/stats 与三个 top20 分布 */
export function fetchClusterOverview(clusterName: string, targetUsername?: string): Promise<ClusterOverview> {
  return apiClient.get('/joblens/cluster_overview', {
    params: { cluster_name: clusterName, target_username: targetUsername },
  }).then(unwrapData<ClusterOverview>)
}

/** RUNNING 作业实时样本行数组（无样本行 live 字段零值、采样时间为空串） */
export function fetchRunningJobsLive(clusterName: string, targetUsername?: string): Promise<JobLiveRow[]> {
  return apiClient.get('/joblens/running_jobs_live', {
    params: { cluster_name: clusterName, target_username: targetUsername },
  }).then(unwrapData<RunningJobsLiveData>)
    .then((data) => data.jobs)
}

/** 集群聚合时序：metrics 值序列元素可为 null（该桶无样本、断线，非实测零） */
export function fetchClusterTimeseries(params: ClusterTimeseriesParams): Promise<ClusterTimeseries> {
  return apiClient.get('/joblens/cluster_timeseries', {
    params: {
      cluster_name: params.clusterName,
      collector: params.collector,
      group_by: params.groupBy,
      from: params.from,
      to: params.to,
      interval: params.interval,
      top_n: params.topN,
    },
  }).then(unwrapData<ClusterTimeseries>)
}
