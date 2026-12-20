/**
 * jobsTableRows - 运行中作业表的行视图模型（纯函数，族有效性规则在此落地）。
 *
 * 族有效性：cpu_percent/mem_mb/pid 属 cpumem 采样族，仅 cpu_sample_time 非空时
 * 展示（无样本行后端回零值，直接展示会把"未采样"误读成"实测 0"）；
 * connections 属 net 族，按 net_sample_time 非空展示；有采样时间的实测 0 照常显示 0。
 * 行键用 jobKey 复合键 (cluster_tag, job_id)：双 tag 同 jobid 是两个作业，键不得冲突。
 *
 * 组维度（Task2）：传入 dimension 时 group 列消费 scheduler_groups 所选字段
 * （groupDimensions.groupCell，缺失 '—' 不回退）；未传/null 为 legacy 路径，
 * 沿用旧 group 字段（行为与旧版完全一致）。final-fix I-1：groupUnavailable
 * （响应带新元数据但无可用维度）时 group 列整列「—」：不回退旧 group，
 * 也不跨语义猜测，避免"旧值伪装成新维度"的无标注混合态。
 *
 * 2026-11 R2：cpu 固定 1 位小数（原始值是全精度浮点，直接展示出现
 * 0.6000164066986207% 噪声）；Mem 列拆「最近内存」（最新样本）与「峰值内存」
 * （mem_peak_mb，独立有效性：值 >0 即有数据，允许最近样本 '—' 而峰值有值）；
 * memRequest 保留原始数值供「最近内存」列画申请内存占比条（0/缺失 = 不画）。
 */
import { jobKey, type GroupDimensionId, type JobLiveRow } from '@/api/joblens'
import { formatDurationSince, formatServerTimeLocal } from '@/domain/datetime'

import { groupCell } from '../groupDimensions'

/** 缺失族/缺字段的占位符 */
export const EMPTY_CELL = '—'

export interface JobsTableRowVM {
  /** jobKey 复合键：el-table row-key，双 tag 同 jobid 不冲突 */
  key: string
  jobId: string
  owner: string
  jobType: string
  group: string
  host: string
  startTime: string
  cpu: string
  /** CPU 原始数值（%）：着色深浅用；表头不提供该列排序（R1 决策） */
  cpuNum: number
  mem: string
  /** 最近内存原始数值（MiB）：申请内存占比条分子用 */
  memNum: number
  /** 峰值内存文案（独立于 cpumem 族有效性：峰值来自自开始的 max 聚合） */
  memPeak: string
  /** 申请内存原始值（MiB；0/缺失 = 未上报，占比条不画） */
  memRequest: number
  connections: string
  duration: string
}

function orDash(value: string | undefined): string {
  return value && value.trim() !== '' ? value : EMPTY_CELL
}

/**
 * Mem 列显式 MiB 文案：原始数值已是 MiB（mem_mb 契约），无二次换算；
 * 最多 2 位小数、整数不强补 .00（0 → '0 MiB'、1024 → '1024 MiB'、612.5 → '612.5 MiB'）。
 */
export function formatMiB(value: number): string {
  return `${Math.round(value * 100) / 100} MiB`
}

/** CPU 固定 1 位小数（12.5 → '12.5%'、0.6000164 → '0.6%'、实测 0 → '0%'） */
export function formatCpuPercent(value: number): string {
  return `${Math.round(value * 10) / 10}%`
}

/** 族有效性单元格：采样时间非空才格式化取值，否则 '—' */
function familyCell(sampleTime: string, format: () => string): string {
  return sampleTime.trim() !== '' ? format() : EMPTY_CELL
}

/**
 * 时长文案见 domain/datetime formatDurationSince（此处 re-export 供既有引用）。
 */
export { formatDurationSince }

export function buildJobsTableRows(
  rows: JobLiveRow[],
  now: Date,
  groupDimension?: GroupDimensionId | null,
  groupUnavailable?: boolean,
): JobsTableRowVM[] {
  return rows.map((row) => ({
    key: jobKey(row),
    jobId: row.job_id,
    owner: orDash(row.owner),
    jobType: orDash(row.job_type),
    // 组维度模式只信 scheduler_groups 所选字段（缺失 '—' 不回退）；
    // 元数据不可用（final-fix I-1）：整列 '—'，不静默回退旧 group；
    // legacy（未选维度/旧响应）保持旧 group 字段
    group: groupUnavailable
      ? EMPTY_CELL
      : (groupDimension ? groupCell(row.scheduler_groups, groupDimension) : orDash(row.group)),
    host: orDash(row.host),
    startTime: row.job_start_time ? formatServerTimeLocal(row.job_start_time) : EMPTY_CELL,
    cpu: familyCell(row.cpu_sample_time, () => formatCpuPercent(row.cpu_percent)),
    cpuNum: row.cpu_sample_time.trim() !== '' ? row.cpu_percent : 0,
    mem: familyCell(row.cpu_sample_time, () => formatMiB(row.mem_mb)),
    memNum: row.cpu_sample_time.trim() !== '' ? row.mem_mb : 0,
    // 峰值独立判定：>0 即有聚合数据（最近样本可能因 10 分钟窗失效而 '—'）
    memPeak: row.mem_peak_mb && row.mem_peak_mb > 0 ? formatMiB(row.mem_peak_mb) : EMPTY_CELL,
    memRequest: row.mem_request_mb && row.mem_request_mb > 0 ? row.mem_request_mb : 0,
    connections: familyCell(row.net_sample_time, () => String(row.connections)),
    duration: formatDurationSince(row.job_start_time, now),
  }))
}
