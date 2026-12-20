import apiClient from './index'
import { unwrapData } from './_envelope'

export interface AdminDiagnostic {
  status: string
  error?: string
  data?: unknown
}

export interface AdminNode {
  id: string
  hostname: string
  cluster_names: string[]
  tags: string[]
  status: string
  config_match: string
  scheduler_state?: string
  hardware: {
    cpu_model: string
    cpu_arch: string
    physical_cores: number | null
    threads: number | null
    memory_bytes: number | null
    system_memory_bytes: number | null
    gpus: { model: string, count: number, memory_bytes?: number }[] | null
    source: string
    updated_at?: string
  }
  running_jobs: number
  last_sample_at: string | null
  collection_status: string
  diagnostics: { rpc: AdminDiagnostic, collectors: AdminDiagnostic, writers: AdminDiagnostic }
}

export interface AdminJob {
  key: string
  cluster_name: string
  cluster_type: string
  tag: string
  job_id: string
  owner: string
  status: string
  submitted_at: string
  nodes: string[]
  slot?: string
  hepjob_job_type?: string
  hepjob_real_group?: string
  node_refs: {
    hostname: string
    node_id?: string
    in_scope: boolean
    collectors: Record<string, { registration: string, sample_status: string, latest_at?: string, period_ms?: number }>
    steps?: { step_id: string, collectors: Record<string, { registration: string, sample_status: string, latest_at?: string, period_ms?: number }> }[]
  }[]
  metrics: { cpu_cores: number | null, rss_bytes: number | null, io_bytes_per_second: number | null }
  batch_eligible: boolean
}

export interface AdminOverview {
  job_filter?: AdminJobFilters
  generated_at: string
  clusters: { name: string, display_name: string, type: string, tags: string[] }[]
  collectors: string[]
  nodes: AdminNode[]
  jobs: AdminJob[]
  sources: { cluster_name: string, tag: string, status: string, error?: string, complete: boolean }[]
  summary: {
    registered_nodes: number
    config_known_nodes: number
    physical_cores: number | null
    threads: number | null
    memory_bytes: number | null
    system_memory_bytes: number | null
    gpu_count: number | null
    status_counts: Record<string, number>
    cpu_models: Record<string, number>
    gpu_models: Record<string, number>
    job_status_counts: Record<string, number>
    user_counts: Record<string, number>
    in_scope_instances: number
    sampled_instances: number
    coverage_complete: boolean
  }
  top: { cpu: AdminJob[], rss: AdminJob[], io: AdminJob[] }
}

export interface BatchItem {
  job_id: string
  step_id?: string
  tag: string
  submitted_at: string
  owner: string
  hostname: string
  node_id?: string
  collectors: string[]
  status: string
  message: string
  registered_at?: string
  sampled_at?: string
  deadline?: string
}

export interface CollectionBatch {
  id: string
  cluster_name: string
  actor: string
  created_at: string
  updated_at: string
  status: string
  items: BatchItem[]
}

export interface BatchRequest {
  cluster_name: string
  jobs: { tag: string, job_id: string, submitted_at: string }[]
}

export interface BatchPreview {
  cluster_name: string
  items: BatchItem[]
}

const base = '/joblens/admin'

export interface AdminJobFilters {
  hepjob_job_type?: string
  hepjob_real_group?: string
}

export function getAdminOverview(params: AdminJobFilters & { cluster_name?: string } = {}, signal?: AbortSignal): Promise<AdminOverview> {
  return apiClient.get(`${base}/overview`, { params, signal }).then(unwrapData<AdminOverview>)
}

export function getAdminNode(id: string, signal?: AbortSignal, filters: AdminJobFilters = {}): Promise<AdminNode & { jobs: AdminJob[] }> {
  return apiClient.get(`${base}/nodes/${encodeURIComponent(id)}`, { params: filters, signal }).then(unwrapData<AdminNode & { jobs: AdminJob[] }>)
}

export function previewCollectionBatch(request: BatchRequest): Promise<BatchPreview> {
  return apiClient.post(`${base}/collection-batches/preview`, request).then(unwrapData<BatchPreview>)
}

export function createCollectionBatch(request: BatchRequest & { idempotency_key: string }): Promise<CollectionBatch> {
  return apiClient.post(`${base}/collection-batches`, request).then(unwrapData<CollectionBatch>)
}

export function getCollectionBatches(): Promise<{ items: CollectionBatch[] }> {
  return apiClient.get(`${base}/collection-batches`).then(unwrapData<{ items: CollectionBatch[] }>)
}

export function getCollectionBatch(id: string): Promise<CollectionBatch> {
  return apiClient.get(`${base}/collection-batches/${encodeURIComponent(id)}`).then(unwrapData<CollectionBatch>)
}
