import { afterEach, describe, expect, it, vi } from 'vitest'
import { webcrypto } from 'node:crypto'
import type { AdminJob, AdminNode } from '@/api/admin'
import { filterOverview, summarizeOverview, selectBatchJobs, topJobs, formatCapacity, observationRoute, createBatchKey } from '@/domain/adminOverview'

afterEach(() => vi.unstubAllGlobals())

function node(id: string, overrides: Partial<AdminNode> = {}): AdminNode {
  return {
    id, hostname: `${id}.example`, cluster_names: ['cluster-a'], tags: ['cpu'], status: 'online', config_match: 'matched',
    hardware: { cpu_model: 'EPYC', cpu_arch: 'x86_64', physical_cores: 32, threads: 64, memory_bytes: 128 * 1024 ** 3, system_memory_bytes: null, gpus: [], source: 'config' },
    running_jobs: 1, last_sample_at: null, collection_status: 'unknown', diagnostics: { rpc: { status: 'unknown' }, collectors: { status: 'unknown' }, writers: { status: 'unknown' } },
    ...overrides,
  }
}

function job(key: string, overrides: Partial<AdminJob> = {}): AdminJob {
  return {
    key, job_id: key, cluster_name: 'cluster-a', cluster_type: 'condor', tag: 'cpu', owner: 'alice', status: 'RUNNING', submitted_at: '2026-09-23T00:00:00Z',
    nodes: ['n1.example'], node_refs: [{ hostname: 'n1.example', node_id: 'n1', in_scope: true, collectors: {} }],
    metrics: { cpu_cores: null, rss_bytes: null, io_bytes_per_second: null }, batch_eligible: true, ...overrides,
  }
}

describe('admin overview cohorts', () => {
  const known = node('n1')
  const unknown = node('n2', { config_match: 'missing', hardware: { cpu_model: '', cpu_arch: '', physical_cores: null, threads: null, memory_bytes: null, system_memory_bytes: null, gpus: null, source: 'unknown' } })
  const outside = job('3', { nodes: ['outside.example'], node_refs: [{ hostname: 'outside.example', in_scope: false, collectors: {} }] })

  it('keeps out-of-scope jobs in the unfiltered table without inventing nodes', () => {
    const result = filterOverview([known, unknown], [job('1'), outside], {})
    expect(result.nodes.map(n => n.id)).toEqual(['n1', 'n2'])
    expect(result.jobs.map(j => j.key)).toEqual(['1', '3'])
  })

  it('limits jobs to the registered hardware cohort when memory or CPU is filtered', () => {
    const result = filterOverview([known, unknown], [job('1'), outside], { cpuModel: 'EPYC', minMemoryGiB: 64 })
    expect(result.nodes.map(n => n.id)).toEqual(['n1'])
    expect(result.jobs.map(j => j.key)).toEqual(['1'])
  })

  it('retains registered hosts referenced by current cluster and tag jobs when node metadata is unknown', () => {
    const referenced = node('n1', { cluster_names: [], tags: [] })
    const ambiguousJob = job('1', { batch_eligible: false, node_refs: [{ hostname: 'n1.example', node_id: 'n1', in_scope: true, collectors: { cpumem: { registration: 'unknown', sample_status: 'unknown' } } }] })
    const result = filterOverview([referenced], [ambiguousJob], { cluster: 'cluster-a', tag: 'cpu', minMemoryGiB: 64 })
    expect(result.nodes.map(node => node.id)).toEqual(['n1'])
    expect(result.jobs.map(job => job.key)).toEqual(['1'])
    expect(result.jobs[0]?.node_refs[0]?.collectors.cpumem.registration).toBe('unknown')
    expect(selectBatchJobs(result.jobs, ['1'], 'cluster-a')).toEqual([])
  })

  it('never expands a cluster cohort from out-of-scope references or another cluster or tag', () => {
    const registered = ['n1', 'n2', 'n3'].map(id => node(id, { cluster_names: [], tags: [] }))
    const relatedJobs = [
      job('1', { node_refs: [{ hostname: 'n1.example', node_id: 'n1', in_scope: false, collectors: {} }] }),
      job('2', { cluster_name: 'cluster-b', node_refs: [{ hostname: 'n2.example', node_id: 'n2', in_scope: true, collectors: {} }] }),
      job('3', { tag: 'gpu', node_refs: [{ hostname: 'n3.example', node_id: 'n3', in_scope: true, collectors: {} }] }),
      job('4', { node_refs: [{ hostname: 'outside.example', node_id: 'outside', in_scope: true, collectors: {} }] }),
    ]
    expect(filterOverview(registered, relatedJobs, { cluster: 'cluster-a', tag: 'cpu' }).nodes).toEqual([])
  })

  it('node selection matches exact registry IDs and never hostname prefixes', () => {
    const result = filterOverview([known, unknown], [job('1'), job('2', { node_refs: [{ hostname: 'n1.example-extra', in_scope: false, collectors: {} }] })], { nodeId: 'n1' })
    expect(result.jobs.map(j => j.key)).toEqual(['1'])
  })

  it('combines exact ClassAd fields independently of scheduler tags and keeps the node inventory', () => {
    const list = [
      job('1', { hepjob_job_type: 'sim', hepjob_real_group: 'juno' }),
      job('2', { hepjob_job_type: 'sim', hepjob_real_group: 'other' }),
      job('3', { hepjob_job_type: 'Sim', hepjob_real_group: 'juno' }),
      job('4'),
    ]
    expect(filterOverview([known, unknown], list, { hepJobType: 'sim' }).jobs.map(j => j.key)).toEqual(['1', '2'])
    expect(filterOverview([known, unknown], list, { hepRealGroup: 'juno' }).jobs.map(j => j.key)).toEqual(['1', '3'])
    const result = filterOverview([known, unknown], list, { hepJobType: 'sim', hepRealGroup: 'juno', tag: 'cpu' })
    expect(result.jobs.map(j => j.key)).toEqual(['1'])
    expect(result.nodes.map(n => n.id)).toEqual(['n1', 'n2'])
    expect(filterOverview([known, unknown], list, {}).jobs).toHaveLength(4)
    expect(observationRoute(list[0]!).query.real_group).toBe('cpu')
  })

  it('unknown GPU configuration does not mean a configured GPU count of zero', () => {
    expect(filterOverview([known, unknown], [], { gpuModel: '__none__' }).nodes.map(n => n.id)).toEqual(['n1'])
    expect(filterOverview([known, unknown], [], { gpuModel: '__unknown__' }).nodes.map(n => n.id)).toEqual(['n2'])
    expect(summarizeOverview([unknown], []).gpuCount).toBeNull()
    expect(formatCapacity(null)).toBe('未知')
    expect(formatCapacity(0)).toBe('0')
  })

  it('reports known capacity subtotal and unknown configuration count separately', () => {
    const summary = summarizeOverview([known, unknown], [job('1'), outside])
    expect(summary).toMatchObject({ registeredNodes: 2, configKnownNodes: 1, unknownConfigNodes: 1, physicalCores: 32, threads: 64, memoryBytes: 137438953472, gpuCount: 0, jobCount: 2, inScopeInstances: 1, sampledInstances: 0 })
  })

  it('recognizes agent hardware even without a matching inventory entry and keeps unknown GPUs null', () => {
    const agentNode = node('agent', { config_match: 'missing', hardware: { ...known.hardware, memory_bytes: null, system_memory_bytes: 64 * 1024 ** 3, gpus: null, source: 'agent' } })
    expect(summarizeOverview([agentNode], [])).toMatchObject({ configKnownNodes: 1, memoryBytes: null, systemMemoryBytes: 68719476736, gpuCount: null })
    expect(filterOverview([agentNode], [], { minMemoryGiB: 32 }).nodes.map(n => n.id)).toEqual(['agent'])
  })

  it('counts GPU models by device count without fabricating a model for unknown configurations', () => {
    const gpuNode = node('gpu', { hardware: { ...known.hardware, gpus: [{ model: 'A100', count: 4 }, { model: 'A30', count: 2 }] } })
    expect(summarizeOverview([gpuNode, unknown], []).gpuModels).toEqual({ A100: 4, A30: 2 })
  })

  it('counts user and model names that overlap with object prototype names', () => {
    expect(summarizeOverview([known], [job('1', { owner: 'constructor' })]).userCounts.constructor).toBe(1)
  })

  it('uses fresh samples on registered node instances to calculate coverage', () => {
    const sampled = job('1', { node_refs: [
      { hostname: 'n1.example', node_id: 'n1', in_scope: true, collectors: { proc: { registration: 'registered', sample_status: 'fresh' } } },
      { hostname: 'outside.example', in_scope: false, collectors: { proc: { registration: 'registered', sample_status: 'fresh' } } },
    ] })
    expect(summarizeOverview([known], [sampled])).toMatchObject({ inScopeInstances: 1, sampledInstances: 1 })
    expect(summarizeOverview([known], [{ ...sampled, status: 'STOP' }])).toMatchObject({ inScopeInstances: 0, sampledInstances: 0 })
  })

  it('excludes unknown metrics from rankings while preserving actual zero samples', () => {
    expect(topJobs([job('1'), job('2', { metrics: { cpu_cores: 0, rss_bytes: null, io_bytes_per_second: null } }), job('3', { metrics: { cpu_cores: 4, rss_bytes: null, io_bytes_per_second: null } })], 'cpu_cores').map(j => j.key)).toEqual(['3', '2'])
  })
})

describe('admin collection selection', () => {
  it('generates distinct UUIDs on internal HTTP sites without crypto.randomUUID', () => {
    vi.stubGlobal('crypto', { getRandomValues: webcrypto.getRandomValues.bind(webcrypto) })
    const first = createBatchKey()
    expect(first).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    expect(createBatchKey()).not.toBe(first)
  })
  it('requires the current cluster and running eligible jobs, removing hidden or changed jobs', () => {
    const jobs = [job('1'), job('2', { cluster_name: 'cluster-b' }), job('3', { status: 'STOP' }), job('4', { batch_eligible: false })]
    expect(selectBatchJobs(jobs, ['1', '2', '3', '4', 'missing'], 'cluster-a').map(j => j.key)).toEqual(['1'])
    expect(selectBatchJobs(jobs, ['1'], '')).toEqual([])
  })

  it('caps a request at 50 unique jobs even when select-all contains duplicates', () => {
    const jobs = Array.from({ length: 51 }, (_, i) => job(String(i + 1)))
    expect(selectBatchJobs(jobs, ['1', ...jobs.map(j => j.key)], 'cluster-a')).toHaveLength(50)
  })

  it('opens the existing detail page with explicit observation, owner and scheduler tag context', () => {
    expect(observationRoute(job('75155982.0'))).toEqual({ path: '/joblens/detail', query: { jobid: '75155982.0', cluster_name: 'cluster-a', target_username: 'alice', real_group: 'cpu', observe_only: '1' } })
  })
})
