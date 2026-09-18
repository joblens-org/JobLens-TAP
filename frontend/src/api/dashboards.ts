/**
 * Dashboard / Collector API：采集器元数据 + 仪表盘 CRUD。
 */
import type { AxiosResponse } from 'axios'

import apiClient from './index'
import { unwrapData } from './_envelope'
import { JoblensApiError, extractRawMessage } from '../utils/errors'
import type {
  CollectorMeta, DashboardConfigV2, DashboardRow, ApiEnvelope,
} from './types'

export function getCollectors(): Promise<CollectorMeta[]> {
  return apiClient
    .get('/joblens/collectors')
    .then(unwrapData<{ collectors: CollectorMeta[] }>)
    .then((data) => data.collectors)
}

export function getDashboard(uid: string): Promise<DashboardRow | null> {
  return apiClient
    .get(`/joblens/dashboards/${uid}`)
    .then((res: AxiosResponse) => {
      const payload = res.data as ApiEnvelope<DashboardRow | null> | null
      const status = payload?.status
      if (status === '200') return payload?.data ?? null
      if (status === '404') return null
      throw new JoblensApiError(String(status ?? ''), extractRawMessage(payload) ?? '')
    })
}

export function saveDashboard(uid: string, title: string, config: DashboardConfigV2): Promise<void> {
  return apiClient
    .put(`/joblens/dashboards/${uid}`, { title, config: JSON.stringify(config) })
    .then((res: AxiosResponse) => {
      const payload = res.data as ApiEnvelope<unknown> | null
      if (payload?.status !== '200') {
        throw new JoblensApiError(String(payload?.status ?? ''), extractRawMessage(payload) ?? '')
      }
    })
}

export function deleteDashboard(uid: string): Promise<void> {
  return apiClient.delete(`/joblens/dashboards/${uid}`).then((res: AxiosResponse) => {
    const payload = res.data as ApiEnvelope<unknown> | null
    if (payload?.status !== '200') {
      throw new JoblensApiError(String(payload?.status ?? ''), extractRawMessage(payload) ?? '')
    }
  })
}

export function listDashboards(): Promise<unknown[]> {
  return apiClient.get('/joblens/dashboards').then(unwrapData<unknown[]>)
}
