/**
 * 监控相关 API：健康检查/监控数据/采集触发/监控状态/历史记录。
 */
import type { AxiosResponse } from 'axios'

import apiClient from './index'
import { unwrapData } from './_envelope'
import type {
  HealthResponse, JobMonitorDataQuery, JobMonitorDataResponse, JobOptData, JobOptResponse, JobIsMonitoredData, JobIsMonitoredResponse, JobsAreMonitoringData, JobsAreMonitoringResponse, MonitorRecordData, MonitorRecordResponse, UserMonitorRecordQuery, UserMonitorRecord, JobRecordQuery, JobRecordResponse,
} from './types'

export function checkHealth(): Promise<HealthResponse> {
  return apiClient.get('/joblens/health').then((res: AxiosResponse) => res.data)
}

export function getJobMonitorData(data: JobMonitorDataQuery): Promise<JobMonitorDataResponse> {
  return apiClient.post('/joblens/job_monitor_data', data).then((res: AxiosResponse) => res.data)
}

export function joblensJobOpt(data: JobOptData): Promise<JobOptResponse> {
  return apiClient.post('/joblens/job_opt', data).then((res: AxiosResponse) => res.data)
}

export function getJobIsMonitored(data: JobIsMonitoredData): Promise<JobIsMonitoredResponse> {
  return apiClient.post('/joblens/job_is_monitoring', data).then((res: AxiosResponse) => res.data)
}

export function getJobsAreMonitoring(data: JobsAreMonitoringData): Promise<JobsAreMonitoringResponse> {
  return apiClient.post('/joblens/jobs_are_monitoring', data).then((res: AxiosResponse) => res.data)
}

export function addMonitoredJobToHis(data: MonitorRecordData): Promise<MonitorRecordResponse> {
  return apiClient.post('/joblens/monitor_record', data).then((res: AxiosResponse) => res.data)
}

export function getUserMonitorRecords(query: UserMonitorRecordQuery): Promise<UserMonitorRecord[]> {
  return apiClient.get('/joblens/user_records', { params: query }).then(unwrapData<UserMonitorRecord[]>)
}

export function updateMonitorRecordNote(id: number, note: string): Promise<{ note: string }> {
  return apiClient.patch(`/joblens/monitor_records/${id}/note`, { note }).then(unwrapData<{ note: string }>)
}

export function updateMonitorRecordArchive(id: number, archived: boolean): Promise<{ archived: boolean }> {
  return apiClient.patch(`/joblens/monitor_records/${id}/archive`, { archived }).then(unwrapData<{ archived: boolean }>)
}

export function getJobIsRecorded(query: JobRecordQuery): Promise<JobRecordResponse> {
  return apiClient.get('/joblens/is_recorded', { params: query }).then(unwrapData<JobRecordResponse>)
}
