/**
 * 分享与 Agent Token API：统一令牌模型下分享链接由前端本地构造（服务端创建端点已随
 * 公网收敛删除），本模块仅保留用户级访问令牌管理。
 */
import apiClient from './index'
import { unwrapData } from './_envelope'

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
