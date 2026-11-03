import { describe, expect, it } from 'vitest'

import type { JobLiveRow } from '@/api/joblens'

import {
  buildLiveLookup,
  connectionsCellText,
  cpuCellClass,
  cpuCellText,
  durationCellText,
  findLiveRow,
  memCellText,
  schedulerJobKey,
} from '../runningLiveColumns'

/**
 * fixture 键名红线：调度器行用真实 query_job 键（jobId/_cluster_tag/jobStartTime…），
 * live 行用真实 running_jobs_live 键（job_id/cluster_tag/…），不得预统一字段名。
 */
function liveRow(overrides: Partial<JobLiveRow> = {}): JobLiveRow {
  return {
    job_id: '21601.0',
    cluster_tag: 'tagA',
    owner: 'wzycc',
    job_type: 'jupyter',
    group: 'juno',
    host: 'node01',
    job_start_time: '2026-11-03T09:00:00+08:00',
    cpu_percent: 12.5,
    mem_mb: 2048,
    connections: 7,
    pid: '4320',
    cpu_sample_time: '2026-11-03T09:00:10+08:00',
    net_sample_time: '2026-11-03T09:00:11+08:00',
    ...overrides,
  }
}

function schedulerRow(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    jobId: '21601.0',
    _cluster_tag: 'tagA',
    jobStatus: 'RUNNING',
    jobSubmitTime: '2026-11-03T07:00:00+08:00',
    jobStartTime: '2026-11-03T08:00:00+08:00',
    JobNodeList: 'user@node01',
    HepJob_RealGroup: 'juno',
    HepJob_JobType: 'jupyter',
    owner: 'wzycc',
    ...overrides,
  }
}

/** 固定"当前时间"，时长断言确定性 */
const NOW = new Date('2026-11-03T09:00:00+08:00')
const DASH = '—'

describe('复合键合并（schedulerJobKey ↔ jobKey，字段名适配）', () => {
  it('双 tag 同 jobid 的两行分别合并到正确的调度器行，CPU 不串行', () => {
    const liveByKey = buildLiveLookup([
      liveRow({
        cluster_tag: 'tagA', job_id: '21601.0',
        cpu_percent: 10.5, mem_mb: 1024, connections: 3,
      }),
      liveRow({
        cluster_tag: 'tagB', job_id: '21601.0',
        cpu_percent: 99.9, mem_mb: 8192, connections: 8,
      }),
    ])
    const rowA = findLiveRow(liveByKey, schedulerRow({ _cluster_tag: 'tagA' }))
    const rowB = findLiveRow(liveByKey, schedulerRow({ _cluster_tag: 'tagB' }))

    expect(cpuCellText(rowA)).toBe('10.5%')
    expect(memCellText(rowA)).toBe('1024')
    expect(connectionsCellText(rowA)).toBe('3')
    expect(cpuCellText(rowB)).toBe('99.9%')
    expect(memCellText(rowB)).toBe('8192')
    expect(connectionsCellText(rowB)).toBe('8')
  })

  it('调度器行复合键是 JSON.stringify([_cluster_tag, jobId])，不是裸 jobid', () => {
    expect(schedulerJobKey(schedulerRow())).toBe(JSON.stringify(['tagA', '21601.0']))
    expect(schedulerJobKey(schedulerRow())).not.toBe('21601.0')
  })

  it('调度器行无 _cluster_tag（旧数据形状）→ 查不到 live 行，列回落无样本', () => {
    const liveByKey = buildLiveLookup([liveRow()])
    expect(findLiveRow(liveByKey, schedulerRow({ _cluster_tag: undefined }))).toBeUndefined()
    expect(cpuCellText(findLiveRow(liveByKey, schedulerRow({ _cluster_tag: undefined })))).toBe(DASH)
  })
})

describe('族有效性（同 Task 8：缺失族显示 —，实测零显示 0）', () => {
  it('双族（两采样时间均非空）：CPU/Mem/连接照常显示实测值', () => {
    const liveByKey = buildLiveLookup([liveRow()])
    const live = findLiveRow(liveByKey, schedulerRow())
    expect(cpuCellText(live)).toBe('12.5%')
    expect(memCellText(live)).toBe('2048')
    expect(connectionsCellText(live)).toBe('7')
  })

  it('cpu_sample_time 为空（后端回零值）：CPU/Mem 显示 —，不得误读为实测 0', () => {
    const liveByKey = buildLiveLookup([liveRow({ cpu_sample_time: '', cpu_percent: 0, mem_mb: 0 })])
    const live = findLiveRow(liveByKey, schedulerRow())
    expect(cpuCellText(live)).toBe(DASH)
    expect(memCellText(live)).toBe(DASH)
    expect(connectionsCellText(live)).toBe('7')
  })

  it('net_sample_time 为空：连接显示 —，CPU/Mem 照常', () => {
    const liveByKey = buildLiveLookup([liveRow({ net_sample_time: '', connections: 0 })])
    const live = findLiveRow(liveByKey, schedulerRow())
    expect(connectionsCellText(live)).toBe(DASH)
    expect(cpuCellText(live)).toBe('12.5%')
    expect(memCellText(live)).toBe('2048')
  })

  it('无 live 行（查不到/非 RUNNING）：三列全 —，时长列不受影响', () => {
    const live = findLiveRow(buildLiveLookup([]), schedulerRow())
    expect(cpuCellText(live)).toBe(DASH)
    expect(memCellText(live)).toBe(DASH)
    expect(connectionsCellText(live)).toBe(DASH)
    expect(durationCellText(schedulerRow(), NOW)).not.toBe(DASH)
  })

  it('实测零：有采样时间且值为 0 → 显示 0（0 与未采样语义不同）', () => {
    const liveByKey = buildLiveLookup([liveRow({ cpu_percent: 0, mem_mb: 0, connections: 0 })])
    const live = findLiveRow(liveByKey, schedulerRow())
    expect(cpuCellText(live)).toBe('0%')
    expect(memCellText(live)).toBe('0')
    expect(connectionsCellText(live)).toBe('0')
  })
})

describe('CPU% 着色阈值（族有效才参与）', () => {
  it('≥95 → live-cpu-critical（红）', () => {
    expect(cpuCellClass(liveRow({ cpu_percent: 95 }))).toBe('live-cpu-critical')
    expect(cpuCellClass(liveRow({ cpu_percent: 99.9 }))).toBe('live-cpu-critical')
  })

  it('≥80 且 <95 → live-cpu-warning（橙）', () => {
    expect(cpuCellClass(liveRow({ cpu_percent: 80 }))).toBe('live-cpu-warning')
    expect(cpuCellClass(liveRow({ cpu_percent: 94.9 }))).toBe('live-cpu-warning')
  })

  it('<80 → 不着色', () => {
    expect(cpuCellClass(liveRow({ cpu_percent: 79.9 }))).toBe('')
    expect(cpuCellClass(liveRow({ cpu_percent: 0 }))).toBe('')
  })

  it('无样本（cpu_sample_time 空）或无 live 行 → 不着色', () => {
    expect(cpuCellClass(liveRow({ cpu_sample_time: '', cpu_percent: 99.9 }))).toBe('')
    expect(cpuCellClass(undefined)).toBe('')
  })
})

describe('运行时长（调度器行 jobStartTime → now）', () => {
  it('小时级：1h0m0s', () => {
    expect(durationCellText(schedulerRow(), NOW)).toBe('1h0m0s')
  })

  it('jobStartTime 缺失 → —', () => {
    expect(durationCellText(schedulerRow({ jobStartTime: undefined }), NOW)).toBe(DASH)
  })
})
