/**
 * 分享与 Agent Token API：Job 数据链接创建 + 用户级 Agent Token 管理。
 */
import apiClient from './index'
import { unwrapData } from './_envelope'

/** Job 数据分享链接记录 */
export interface JobShareData {
  token: string
  url: string
  expires_at: string
  cluster_name?: string
  job_id?: string
}

/** 创建 Job 分享链接入参 */
export interface JobShareQuery {
  cluster_name: string
  job_id: string
  user_groups?: string[]
}

/** Agent Token 记录（每用户单行） */
export interface AgentTokenData {
  username: string
  token: string
  user_groups: string
  created_at: string
  expires_at: string
  revoked: number
  last_used_at: string | null
}

/** 为指定 Job 幂等创建数据分享链接 */
export function createJobShare(data: JobShareQuery): Promise<JobShareData> {
  return apiClient.post('/joblens/share', data).then(unwrapData<JobShareData>)
}

/** 查询当前用户的 Agent Token；不存在时返回 null */
export function getAgentToken(): Promise<AgentTokenData | null> {
  return apiClient.get('/joblens/agent-token').then(unwrapData<AgentTokenData | null>)
}

/** 创建或轮换当前用户的 Agent Token（旧 token 立即失效） */
export function upsertAgentToken(): Promise<AgentTokenData> {
  return apiClient.post('/joblens/agent-token', {}).then(unwrapData<AgentTokenData>)
}

/** 撤销当前用户的 Agent Token */
export function revokeAgentToken(): Promise<null> {
  return apiClient.delete('/joblens/agent-token').then(unwrapData<null>)
}
