/**
 * 作业相关 API：集群/服务/作业列表/用户组/作业存在性。
 */
import type { AxiosResponse } from 'axios'

import apiClient from './index'
import { unwrapData, unwrapArray } from './_envelope'
import type {
  ClusterInfo, JoblensService, HtcJobQuery, HtcJobPage, UserGroupQuery, UserGroupInfo, JobExistData, JobExistResponse,
} from './types'

export function getClusters(): Promise<ClusterInfo[]> {
  return apiClient.get('/joblens/query_clusters').then(unwrapArray<ClusterInfo>)
}

export function getJoblensServices(): Promise<JoblensService[]> {
  return apiClient.get('/joblens/query_services').then(unwrapArray<JoblensService>)
}

export function getHtcJobs(query: HtcJobQuery): Promise<HtcJobPage> {
  return apiClient.get('/joblens/query_job', { params: query }).then(unwrapData<HtcJobPage>)
}

export function getUserGroups(query: UserGroupQuery): Promise<UserGroupInfo[]> {
  return apiClient.get('/joblens/user_groups', { params: query }).then(unwrapData<UserGroupInfo[]>)
}

export function jobIsExist(data: JobExistData): Promise<JobExistResponse> {
  return apiClient.post('/joblens/job_is_exist', data).then((res: AxiosResponse) => res.data)
}
