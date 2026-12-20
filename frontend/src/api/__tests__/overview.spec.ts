import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AxiosResponse, InternalAxiosRequestConfig } from 'axios'

import apiClient from '@/api/index'
import {
  fetchClusterOverview, fetchRunningJobsLive, fetchClusterTimeseries, jobKey,
} from '@/api/joblens'

// fixture 与后端真实序列化逐键同源（backend/internal/vizapi/jobs_test.go / jobs_ts_test.go），
// 不得自行改字段名；键契约：总览 {total,stats,by_job_type,by_host,by_group}、
// live 行 {job_id,cluster_tag,owner,job_type,group,host,job_start_time,
// cpu_percent,mem_mb,connections,pid,cpu_sample_time,net_sample_time}、
// 时序 {timestamps,metrics}（值序列元素可为 null=断线，非实测零）。
const overviewData = {
  total: 5,
  stats: { total: 5, running: 3, idle: 1, holding: 1, completed: 0, other: 0 },
  by_job_type: [
    { name: 'jupyter', count: 2 },
    { name: 'simulation', count: 1 },
  ],
  by_host: [
    { name: 'node01', count: 2 },
    { name: 'node02', count: 1 },
  ],
  by_group: [
    { name: 'juno', count: 2 },
    { name: 'cms', count: 1 },
  ],
}

// 有样本行（jobs_test.go wantFirst）与无样本 RUNNING 行（wantSecond：live 字段零值、
// 两采样时间为空串，键仍全量返回——后端 Go 结构体无 omitempty）
const liveRowWithSample = {
  job_id: '21601.0', cluster_tag: 'tagA', owner: 'wzycc',
  job_type: 'jupyter', group: 'juno', host: 'node01',
  job_start_time: '2026-11-03T09:00:00+08:00',
  cpu_percent: 250, mem_mb: 2, connections: 2, pid: '4320',
  cpu_sample_time: '2026-11-03T09:00:10+08:00', net_sample_time: '2026-11-03T09:00:11+08:00',
}
const liveRowZeroSample = {
  job_id: '21602.0', cluster_tag: 'tagA', owner: 'alice',
  job_type: 'simulation', group: 'cms', host: 'node02',
  job_start_time: '2026-11-03T09:30:00+08:00',
  cpu_percent: 0, mem_mb: 0, connections: 0, pid: '',
  cpu_sample_time: '', net_sample_time: '',
}

type RecordedCall = { url: string | undefined; params: Record<string, unknown> | undefined }
let calls: RecordedCall[] = []
const originalAdapter = apiClient.defaults.adapter

function okRawJsonResponse(config: InternalAxiosRequestConfig, raw: string): AxiosResponse {
  // data 传原始 JSON 字符串，走 axios 默认 transformResponse 真实解析
  //（null 断线点契约要求真实 JSON 序列化链路，不能在测试里预对象化）
  return {
    data: raw,
    status: 200,
    statusText: 'OK',
    headers: {},
    config,
    request: {}
  } as AxiosResponse
}

function respondWith(raw: string): void {
  apiClient.defaults.adapter = async (config) => {
    calls.push({
      url: config.url,
      params: config.params as Record<string, unknown> | undefined,
    })
    return okRawJsonResponse(config, raw)
  }
}

function jsonEnvelope(data: unknown): string {
  return JSON.stringify({ data, meta: {} })
}

describe('集群总览三端点 API 客户端', () => {
  beforeEach(() => {
    calls = []
    // node 测试环境无 window；请求拦截器读 window.__csrfToken（GET 不注入）
    vi.stubGlobal('window', { __csrfToken: null })
  })

  afterEach(() => {
    apiClient.defaults.adapter = originalAdapter
    vi.unstubAllGlobals()
  })

  it('fetchClusterOverview 解析新信封 data 并逐键保留统计与分布', async () => {
    respondWith(jsonEnvelope(overviewData))
    const overview = await fetchClusterOverview('c1')
    expect(overview).toEqual(overviewData)
    expect(overview.stats).toEqual({ total: 5, running: 3, idle: 1, holding: 1, completed: 0, other: 0 })
    expect(overview.by_job_type[0]).toEqual({ name: 'jupyter', count: 2 })
    expect(overview.by_host[1]).toEqual({ name: 'node02', count: 1 })
    expect(overview.by_group[1]).toEqual({ name: 'cms', count: 1 })
    expect(calls[0]).toEqual({ url: '/joblens/cluster_overview', params: { cluster_name: 'c1' } })
  })

  it('fetchClusterOverview 管理员代查时序列化 target_username', async () => {
    respondWith(jsonEnvelope(overviewData))
    await fetchClusterOverview('c1', 'bob')
    expect(calls[0].params).toEqual({ cluster_name: 'c1', target_username: 'bob' })
  })

  it('fetchRunningJobsLive 返回 jobs 行数组并保留无样本行的零值与空采样时间', async () => {
    respondWith(jsonEnvelope({ jobs: [liveRowWithSample, liveRowZeroSample] }))
    const rows = await fetchRunningJobsLive('c1')
    expect(rows).toEqual([liveRowWithSample, liveRowZeroSample])
    expect(rows[1].cpu_percent).toBe(0)
    expect(rows[1].pid).toBe('')
    expect(rows[1].cpu_sample_time).toBe('')
    expect(rows[1].net_sample_time).toBe('')
    expect(calls[0]).toEqual({ url: '/joblens/running_jobs_live', params: { cluster_name: 'c1' } })
  })

  it('fetchRunningJobsLive 管理员代查时序列化 target_username', async () => {
    respondWith(jsonEnvelope({ jobs: [] }))
    await fetchRunningJobsLive('c1', 'bob')
    expect(calls[0].params).toEqual({ cluster_name: 'c1', target_username: 'bob' })
  })

  it('jobKey 以 [cluster_tag, job_id] 复合键区分双 tag 同 jobid', () => {
    expect(jobKey(liveRowWithSample)).toBe(JSON.stringify(['tagA', '21601.0']))
    const tagBRow = { ...liveRowWithSample, cluster_tag: 'tagB' }
    expect(jobKey(tagBRow)).not.toBe(jobKey(liveRowWithSample))
    expect(jobKey({ ...liveRowWithSample, job_id: '300.0' })).not.toBe(jobKey(liveRowWithSample))
  })

  it('fetchClusterTimeseries 解析后 [100,null,0] 断线点原样保留不丢 null', async () => {
    // 契约同 jobs_ts_test.go TestClusterTimeseriesEndpointNullPointSerialization：
    // HTTP JSON 真实序列化为 [100,null,0]（nil→null 不补零）；
    // job 模式 seriesKey = tag|jobid（timeseries_agg.go: refs[idx].Tag + "|" + refs[idx].JobID）
    respondWith('{"data":{"timestamps":["t0","t1","t2"],"metrics":{"cpu_percent":{"tagA|21601.0":[100,null,0]}}},"meta":{}}')
    const ts = await fetchClusterTimeseries({
      clusterName: 'c1', collector: 'cpumem', groupBy: 'job',
      from: '2026-11-03T10:00:00+08:00', to: '2026-11-03T11:00:00+08:00',
    })
    const series = ts.metrics.cpu_percent['tagA|21601.0']
    expect(series).toEqual([100, null, 0])
    expect(series[1]).toBeNull()
    expect(series[0]).toBe(100)
    expect(series[2]).toBe(0)
  })

  it('fetchClusterTimeseries 参数映射 snake_case 且可选参数缺省不序列化', async () => {
    respondWith(jsonEnvelope({ timestamps: [], metrics: {} }))
    await fetchClusterTimeseries({
      clusterName: 'c1', collector: 'cpumem', groupBy: 'job',
      from: '2026-11-03T10:00:00+08:00', to: '2026-11-03T11:00:00+08:00',
    })
    expect(calls[0].url).toBe('/joblens/cluster_timeseries')
    expect(calls[0].params).toEqual({
      cluster_name: 'c1', collector: 'cpumem', group_by: 'job',
      from: '2026-11-03T10:00:00+08:00', to: '2026-11-03T11:00:00+08:00',
    })
  })

  it('fetchClusterTimeseries 显式 interval/topN 透传', async () => {
    respondWith(jsonEnvelope({ timestamps: [], metrics: {} }))
    await fetchClusterTimeseries({
      clusterName: 'c1', collector: 'gpu', groupBy: 'host',
      from: 'F', to: 'T', interval: '5m', topN: 5,
    })
    expect(calls[0].params).toEqual({
      cluster_name: 'c1', collector: 'gpu', group_by: 'host',
      from: 'F', to: 'T', interval: '5m', top_n: 5,
    })
  })
})
