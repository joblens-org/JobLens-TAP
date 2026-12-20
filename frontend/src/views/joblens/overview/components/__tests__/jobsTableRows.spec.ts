import { describe, expect, it } from 'vitest'

import type { JobLiveRow } from '@/api/joblens'
import { jobKey } from '@/api/joblens'

import { buildJobsTableRows, formatCpuPercent, formatDurationSince, formatMiB } from '../jobsTableRows'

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

/** 固定"当前时间"，时长断言确定性 */
const NOW = new Date('2026-11-03T09:00:00+08:00')
const DASH = '—'

describe('formatMiB（task-5：表格 Mem 列显式 MiB，最多 2 位小数）', () => {
  it('小数最多 2 位：440.39453125 → 440.39 MiB', () => {
    expect(formatMiB(440.39453125)).toBe('440.39 MiB')
  })

  it('一位小数不补零：612.5 → 612.5 MiB', () => {
    expect(formatMiB(612.5)).toBe('612.5 MiB')
  })

  it('整数不强补 .00：1024 → 1024 MiB；0 → 0 MiB（实测 0 与缺失 — 语义分开）', () => {
    expect(formatMiB(1024)).toBe('1024 MiB')
    expect(formatMiB(0)).toBe('0 MiB')
  })

  it('mem 单元格走同一格式化（族有效时），原始 MiB 数值无二次换算', () => {
    const rows = buildJobsTableRows([liveRow({ mem_mb: 440.39453125 })], NOW)
    expect(rows[0].mem).toBe('440.39 MiB')
  })
})

describe('buildJobsTableRows 族有效性（缺失族显示 —，实测零显示 0）', () => {
  it('双族（cpumem + net 采样时间均非空）：CPU/Mem/连接照常显示', () => {
    const [row] = buildJobsTableRows([liveRow()], NOW)
    expect(row.cpu).toBe('12.5%')
    expect(row.mem).toBe('2048 MiB')
    expect(row.connections).toBe('7')
  })

  it('仅 net（cpu_sample_time 为空）：CPU/Mem 显示 —，连接显示实测值', () => {
    const [row] = buildJobsTableRows(
      [liveRow({ cpu_sample_time: '', cpu_percent: 0, mem_mb: 0 })],
      NOW,
    )
    expect(row.cpu).toBe(DASH)
    expect(row.mem).toBe(DASH)
    expect(row.connections).toBe('7')
  })

  it('仅 cpumem（net_sample_time 为空）：CPU/Mem 显示实测值，连接显示 —', () => {
    const [row] = buildJobsTableRows([liveRow({ net_sample_time: '' })], NOW)
    expect(row.cpu).toBe('12.5%')
    expect(row.mem).toBe('2048 MiB')
    expect(row.connections).toBe(DASH)
  })

  it('双无（两采样时间均为空）：CPU/Mem/连接全为 —，其余基础列不受影响', () => {
    const [row] = buildJobsTableRows(
      [liveRow({ cpu_sample_time: '', net_sample_time: '' })],
      NOW,
    )
    expect(row.cpu).toBe(DASH)
    expect(row.mem).toBe(DASH)
    expect(row.connections).toBe(DASH)
    expect(row.jobId).toBe('21601.0')
    expect(row.owner).toBe('wzycc')
    expect(row.duration).not.toBe(DASH)
  })

  it('实测零：有采样时间且值为 0 → 显示 0（0 与未采样语义不同）', () => {
    const [row] = buildJobsTableRows(
      [liveRow({ cpu_percent: 0, mem_mb: 0, connections: 0 })],
      NOW,
    )
    expect(row.cpu).toBe('0%')
    expect(row.mem).toBe('0 MiB')
    expect(row.connections).toBe('0')
  })

  it('复合键不冲突：双 tag 同 jobid 是两个作业，各自成行且 row-key 互异', () => {
    const rows = buildJobsTableRows(
      [
        liveRow({ cluster_tag: 'tagA', job_id: '21601.0' }),
        liveRow({ cluster_tag: 'tagB', job_id: '21601.0' }),
      ],
      NOW,
    )
    expect(rows).toHaveLength(2)
    expect(rows[0].key).toBe(jobKey({ cluster_tag: 'tagA', job_id: '21601.0' }))
    expect(rows[1].key).toBe(jobKey({ cluster_tag: 'tagB', job_id: '21601.0' }))
    expect(rows[0].key).not.toBe(rows[1].key)
  })
})

describe('buildJobsTableRows 基础列', () => {
  it('可选字段缺失（owner/type/group/host/start_time）→ —', () => {
    const [row] = buildJobsTableRows(
      [liveRow({ owner: undefined, job_type: undefined, group: undefined, host: undefined, job_start_time: undefined })],
      NOW,
    )
    expect(row.owner).toBe(DASH)
    expect(row.jobType).toBe(DASH)
    expect(row.group).toBe(DASH)
    expect(row.host).toBe(DASH)
    expect(row.startTime).toBe(DASH)
    expect(row.duration).toBe(DASH)
  })

  it('开始时间渲染为本地时区 "YYYY-MM-DD HH:mm:ss" 文本', () => {
    const [row] = buildJobsTableRows([liveRow()], NOW)
    expect(row.startTime).toMatch(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/)
  })
})

describe('R2 CPU/内存展示（2026-11：格式化 + 峰值 + 申请内存）', () => {
  it('formatCpuPercent：1 位小数，全精度噪声被截断', () => {
    expect(formatCpuPercent(12.5)).toBe('12.5%')
    expect(formatCpuPercent(0.6000164066986207)).toBe('0.6%')
    expect(formatCpuPercent(9.9136829478)).toBe('9.9%')
    expect(formatCpuPercent(0)).toBe('0%')
    expect(formatCpuPercent(250)).toBe('250%')
  })

  it('cpuNum/memNum 保留原始数值（着色与占比条用），族缺失时为 0', () => {
    const [row] = buildJobsTableRows([liveRow()], NOW)
    expect(row.cpuNum).toBe(12.5)
    expect(row.memNum).toBe(2048)
    const [missing] = buildJobsTableRows([liveRow({ cpu_sample_time: '' })], NOW)
    expect(missing.cpuNum).toBe(0)
    expect(missing.memNum).toBe(0)
  })

  it('峰值内存独立于 cpumem 族有效性：>0 即展示，最近样本 — 时仍可有值', () => {
    const [row] = buildJobsTableRows(
      [liveRow({ cpu_sample_time: '', mem_peak_mb: 4096.5 })],
      NOW,
    )
    expect(row.mem).toBe(DASH)
    expect(row.memPeak).toBe('4096.5 MiB')
    // 缺席/0（查询失败降级或无样本）→ —
    expect(buildJobsTableRows([liveRow({ mem_peak_mb: undefined })], NOW)[0].memPeak).toBe(DASH)
    expect(buildJobsTableRows([liveRow({ mem_peak_mb: 0 })], NOW)[0].memPeak).toBe(DASH)
  })

  it('申请内存：>0 保留原始 MiB 数值（占比条分母），缺失/0 归一为 0（不画条）', () => {
    expect(buildJobsTableRows([liveRow({ mem_request_mb: 2048 })], NOW)[0].memRequest).toBe(2048)
    expect(buildJobsTableRows([liveRow()], NOW)[0].memRequest).toBe(0)
    expect(buildJobsTableRows([liveRow({ mem_request_mb: 0 })], NOW)[0].memRequest).toBe(0)
  })
})

describe('buildJobsTableRows 组维度（Task2：表格与分布共用同一所选维度）', () => {
  it('传入维度：值取 scheduler_groups 所选字段；组名缺失显示 —，不回退 account/旧 group', () => {
    const rows = buildJobsTableRows(
      [liveRow({ group: 'juno', scheduler_groups: { scheduler: 'slurm', slurm_account: 'gpupwa' } })],
      NOW,
      'slurm_unix_group',
    )
    expect(rows[0].group).toBe(DASH)
  })

  it('Slurm 三维消费：unix_group=physics、account=gpupwa、gid=290；GID 0 显示 0', () => {
    const base = { scheduler: 'slurm' as const, slurm_account: 'gpupwa', slurm_group_name: 'physics', slurm_group_id: 290 }
    expect(buildJobsTableRows([liveRow({ scheduler_groups: base })], NOW, 'slurm_unix_group')[0].group).toBe('physics')
    expect(buildJobsTableRows([liveRow({ scheduler_groups: base })], NOW, 'slurm_account')[0].group).toBe('gpupwa')
    expect(buildJobsTableRows([liveRow({ scheduler_groups: base })], NOW, 'slurm_unix_gid')[0].group).toBe('290')
    expect(
      buildJobsTableRows(
        [liveRow({ scheduler_groups: { scheduler: 'slurm', slurm_account: 'gpupwa', slurm_group_id: 0 } })],
        NOW,
        'slurm_unix_gid',
      )[0].group,
    ).toBe('0')
  })

  it('双字段 Condor：real/acct 各取各字段，不逐行 fallback；scheduler_groups 缺失（旧行）恒 —', () => {
    const groups = { scheduler: 'condor' as const, condor_real_group: 'physics', condor_acct_group: 'BES.physics.default' }
    expect(buildJobsTableRows([liveRow({ scheduler_groups: groups })], NOW, 'condor_real_group')[0].group).toBe('physics')
    expect(buildJobsTableRows([liveRow({ scheduler_groups: groups })], NOW, 'condor_acct_group')[0].group).toBe('BES.physics.default')
    expect(buildJobsTableRows([liveRow({ group: 'juno' })], NOW, 'condor_real_group')[0].group).toBe(DASH)
  })

  it('未传维度（legacy 路径）：值仍取旧 group 字段，既有行为不变', () => {
    expect(buildJobsTableRows([liveRow({ group: 'juno' })], NOW)[0].group).toBe('juno')
    expect(buildJobsTableRows([liveRow({ group: undefined })], NOW, null)[0].group).toBe(DASH)
  })

  it('其余列不受维度影响：dimension 模式下 jobId/cpu 等照常', () => {
    const [row] = buildJobsTableRows([liveRow({ scheduler_groups: { scheduler: 'slurm', slurm_group_name: 'physics' } })], NOW, 'slurm_unix_group')
    expect(row.jobId).toBe('21601.0')
    expect(row.cpu).toBe('12.5%')
    expect(row.mem).toBe('2048 MiB')
  })
})

describe('buildJobsTableRows 元数据不可用（final-fix I-1：不静默回退旧 group）', () => {
  it('groupUnavailable=true：group 列整列 —，旧行 group 值与 scheduler_groups 均不渲染（不混合新旧语义）', () => {
    const rows = buildJobsTableRows(
      [liveRow({ group: 'juno', scheduler_groups: { scheduler: 'slurm', slurm_account: 'gpupwa' } })],
      NOW,
      null,
      true,
    )
    expect(rows[0].group).toBe(DASH)
  })

  it('groupUnavailable=false 且无维度（legacy 路径）：旧 group 值照常，既有行为不变', () => {
    expect(buildJobsTableRows([liveRow({ group: 'juno' })], NOW, null, false)[0].group).toBe('juno')
  })
})

describe('formatDurationSince（job_start_time → now）', () => {
  it('整天：90 天 → 90d0h0m0s', () => {
    expect(formatDurationSince('2026-08-05T09:00:00+08:00', NOW)).toBe('90d0h0m0s')
  })

  it('小时级：1 小时 → 1h0m0s', () => {
    expect(formatDurationSince('2026-11-03T08:00:00+08:00', NOW)).toBe('1h0m0s')
  })

  it('分钟级：30 分钟 → 30m0s；59 秒 → 59s', () => {
    expect(formatDurationSince('2026-11-03T08:30:00+08:00', NOW)).toBe('30m0s')
    expect(formatDurationSince('2026-11-03T08:59:01+08:00', NOW)).toBe('59s')
  })

  it('时钟偏移（开始时间在未来）→ 钳制为 0s，不出现负数', () => {
    expect(formatDurationSince('2026-11-03T09:10:00+08:00', NOW)).toBe('0s')
  })
})
