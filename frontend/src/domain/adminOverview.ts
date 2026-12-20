import type { AdminJob, AdminNode } from '@/api/admin'

export interface OverviewFilters {
  cluster?: string
  cpuModel?: string
  minMemoryGiB?: number
  gpuModel?: string
  tag?: string
  nodeId?: string
  jobStatus?: string
  owner?: string
  search?: string
  hepJobType?: string
  hepRealGroup?: string
}

export function hasConfiguration(node: AdminNode): boolean {
  return Boolean(node.hardware.cpu_model && (node.hardware.memory_bytes ?? node.hardware.system_memory_bytes ?? 0) > 0)
}

export function gpuCount(node: AdminNode): number | null {
  return node.hardware.gpus == null ? null : node.hardware.gpus.reduce((sum, gpu) => sum + gpu.count, 0)
}

export function nodeMemory(node: AdminNode): number | null {
  return node.hardware.memory_bytes ?? node.hardware.system_memory_bytes
}

export function filterOverview(nodes: AdminNode[], jobs: AdminJob[], filters: OverviewFilters) {
  const referencedNodeIds = new Set(jobs
    .filter(job => (!filters.cluster || job.cluster_name === filters.cluster) && (!filters.tag || job.tag === filters.tag))
    .flatMap(job => job.node_refs.filter(ref => ref.in_scope && ref.node_id).map(ref => ref.node_id!)))
  const cohort = nodes.filter(node => {
    if (filters.cluster && !node.cluster_names.includes(filters.cluster) && !referencedNodeIds.has(node.id)) return false
    if (filters.nodeId && node.id !== filters.nodeId) return false
    if (filters.tag && !node.tags.includes(filters.tag) && !referencedNodeIds.has(node.id)) return false
    if (filters.cpuModel === '__unknown__' && node.hardware.cpu_model) return false
    if (filters.cpuModel && filters.cpuModel !== '__unknown__' && node.hardware.cpu_model !== filters.cpuModel) return false
    if (filters.minMemoryGiB && (nodeMemory(node) == null || nodeMemory(node)! < filters.minMemoryGiB * 1024 ** 3)) return false
    if (filters.gpuModel === '__unknown__' && gpuCount(node) !== null) return false
    if (filters.gpuModel === '__none__' && gpuCount(node) !== 0) return false
    if (filters.gpuModel && !filters.gpuModel.startsWith('__') && !node.hardware.gpus?.some(gpu => gpu.model === filters.gpuModel && gpu.count > 0)) return false
    return true
  })
  const ids = new Set(cohort.map(node => node.id))
  const restrictNodes = Boolean(filters.nodeId || filters.cpuModel || filters.minMemoryGiB || filters.gpuModel)
  const selectedJobs = jobs.filter(job => {
    if (filters.cluster && job.cluster_name !== filters.cluster) return false
    if (filters.tag && job.tag !== filters.tag) return false
    if (filters.jobStatus && job.status !== filters.jobStatus) return false
    if (filters.owner && job.owner !== filters.owner) return false
    if (filters.hepJobType && job.hepjob_job_type !== filters.hepJobType) return false
    if (filters.hepRealGroup && job.hepjob_real_group !== filters.hepRealGroup) return false
    if (filters.search && !`${job.job_id} ${job.owner}`.toLowerCase().includes(filters.search.toLowerCase().trim())) return false
    return !restrictNodes || job.node_refs.some(ref => ref.in_scope && ref.node_id && ids.has(ref.node_id))
  })
  return { nodes: cohort, jobs: selectedJobs }
}

function sumKnown(values: (number | null)[]): number | null {
  const known = values.filter((value): value is number => value !== null && Number.isFinite(value))
  return known.length ? known.reduce((sum, value) => sum + value, 0) : null
}

export function countValues(values: string[]): Record<string, number> {
  const counts: Record<string, number> = Object.create(null)
  for (const value of values) counts[value || '未知'] = (counts[value || '未知'] ?? 0) + 1
  return counts
}

export function summarizeOverview(nodes: AdminNode[], jobs: AdminJob[]) {
  const known = nodes.filter(hasConfiguration)
  const ids = new Set(nodes.map(node => node.id))
  const instances = jobs.filter(job => job.status === 'RUNNING').flatMap(job => job.node_refs.filter(ref => ref.in_scope && ref.node_id && ids.has(ref.node_id)))
  const gpuModels: Record<string, number> = Object.create(null)
  for (const gpu of nodes.flatMap(node => node.hardware.gpus ?? [])) {
    const model = gpu.model || '未知型号'
    gpuModels[model] = (gpuModels[model] ?? 0) + gpu.count
  }
  return {
    registeredNodes: nodes.length,
    configKnownNodes: known.length,
    unknownConfigNodes: nodes.length - known.length,
    physicalCores: sumKnown(nodes.map(node => node.hardware.physical_cores)),
    threads: sumKnown(nodes.map(node => node.hardware.threads)),
    memoryBytes: sumKnown(nodes.map(node => node.hardware.memory_bytes)),
    systemMemoryBytes: sumKnown(nodes.map(node => node.hardware.system_memory_bytes)),
    gpuCount: sumKnown(nodes.map(gpuCount)),
    jobCount: jobs.length,
    inScopeInstances: instances.length,
    sampledInstances: instances.filter(ref => Object.values(ref.collectors).some(collector => collector.sample_status === 'fresh')).length,
    statusCounts: countValues(nodes.map(node => node.status)),
    cpuModels: countValues(nodes.map(node => node.hardware.cpu_model)),
    gpuModels,
    jobStatusCounts: countValues(jobs.map(job => job.status)),
    userCounts: countValues(jobs.map(job => job.owner)),
  }
}

export function selectBatchJobs(jobs: AdminJob[], selectedKeys: string[], cluster: string): AdminJob[] {
  if (!cluster) return []
  const eligible = new Map(jobs.filter(job => job.cluster_name === cluster && job.status === 'RUNNING' && job.batch_eligible).map(job => [job.key, job]))
  return [...new Set(selectedKeys)].flatMap(key => eligible.has(key) ? [eligible.get(key)!] : []).slice(0, 50)
}

export function topJobs(jobs: AdminJob[], metric: keyof AdminJob['metrics']): AdminJob[] {
  return jobs.filter(job => job.metrics[metric] !== null && Number.isFinite(job.metrics[metric]))
    .sort((a, b) => b.metrics[metric]! - a.metrics[metric]!).slice(0, 10)
}

export function formatCapacity(value: number | null | undefined): string {
  return value == null || !Number.isFinite(value) ? '未知' : value.toLocaleString('zh-CN', { maximumFractionDigits: 2 })
}

export function formatBytes(value: number | null | undefined): string {
  if (value == null || !Number.isFinite(value)) return '未知'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  const index = value > 0 ? Math.min(Math.floor(Math.log(value) / Math.log(1024)), units.length - 1) : 0
  return `${formatCapacity(value / 1024 ** Math.max(0, index))} ${units[Math.max(0, index)]}`
}

export function observationRoute(job: AdminJob) {
  return { path: '/joblens/detail', query: { jobid: job.job_id, cluster_name: job.cluster_name, target_username: job.owner, real_group: job.tag, observe_only: '1' } }
}

export function createBatchKey(): string {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID()
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6]! & 0x0f) | 0x40
  bytes[8] = (bytes[8]! & 0x3f) | 0x80
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

const labels: Record<string, string> = {
  online: '在线', offline: '离线', healthy: '正常', ok: '正常', success: '成功', error: '错误', unavailable: '不可用', unknown: '未知',
  matched: '已匹配', missing: '缺少配置', ambiguous: '配置匹配不唯一', mismatch: '配置不匹配',
  RUNNING: '运行中', STOP: '已结束', IDLE: '等待运行', HELD: '已挂起', PENDING: '排队中',
  queued: '排队中', ready: '可执行', dispatching: '正在注册', waiting_samples: '等待样本', sampled: '已收到样本',
  config_mismatch: '采集配置冲突', unsupported: '不支持', out_of_scope: '范围外，已跳过', failed: '失败', interrupted: '已中断', no_samples: '未收到样本',
  completed: '已完成', running: '运行中', scheduled: '已调度', idle: '空闲', initializing: '正在初始化', deinitializing: '正在清理', pending: '等待中', registered: '已注册', unregistered: '未注册', fresh: '样本新鲜', stale: '样本过期', none: '无样本',
  config: '配置文件', inventory: '配置清单', agent: '节点上报', mixed: '清单与节点上报', registry: '服务注册表', partial: '不完整', timeout: '超时', stopped: '已停止', active: '进行中',
}

export function statusLabel(status: string | null | undefined): string {
  return status ? labels[status] ?? `其他状态（${status}）` : '未知'
}

export function sampleStatusLabel(status: string | null | undefined): string {
  return status === 'partial' ? '部分采样' : statusLabel(status)
}

export function isBatchActive(status: string): boolean {
  return ['queued', 'ready', 'running', 'active', 'dispatching', 'waiting_samples', 'pending'].includes(status)
}
