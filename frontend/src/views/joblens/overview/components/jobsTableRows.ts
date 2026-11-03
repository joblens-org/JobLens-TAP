/**
 * jobsTableRows - 运行中作业表的行视图模型（纯函数，族有效性规则在此落地）。
 *
 * 族有效性：cpu_percent/mem_mb/pid 属 cpumem 采样族，仅 cpu_sample_time 非空时
 * 展示（无样本行后端回零值，直接展示会把"未采样"误读成"实测 0"）；
 * connections 属 net 族，按 net_sample_time 非空展示；有采样时间的实测 0 照常显示 0。
 * 行键用 jobKey 复合键 (cluster_tag, job_id)：双 tag 同 jobid 是两个作业，键不得冲突。
 */
import { jobKey, type JobLiveRow } from '@/api/joblens'
import { formatServerTimeLocal, parseServerTime } from '@/domain/datetime'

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
  mem: string
  connections: string
  duration: string
}

function orDash(value: string | undefined): string {
  return value && value.trim() !== '' ? value : EMPTY_CELL
}

/** 族有效性单元格：采样时间非空才格式化取值，否则 '—' */
function familyCell(sampleTime: string, format: () => string): string {
  return sampleTime.trim() !== '' ? format() : EMPTY_CELL
}

/**
 * 时长文案（与 utils/format calculateDuration 同风格："1d2h3m4s"）。
 * 起点缺失/无法解析 → '—'；时钟偏移（起点在未来）→ 钳制为 0s。
 */
export function formatDurationSince(startIso: string | undefined, now: Date): string {
  const start = parseServerTime(startIso)
  if (!start) return EMPTY_CELL
  const diffSeconds = Math.max(0, Math.floor((now.getTime() - start.getTime()) / 1000))
  if (diffSeconds < 60) return `${diffSeconds}s`
  if (diffSeconds < 3600) return `${Math.floor(diffSeconds / 60)}m${diffSeconds % 60}s`
  if (diffSeconds < 86400) {
    return `${Math.floor(diffSeconds / 3600)}h${Math.floor((diffSeconds % 3600) / 60)}m${diffSeconds % 60}s`
  }
  return `${Math.floor(diffSeconds / 86400)}d${Math.floor((diffSeconds % 86400) / 3600)}h${Math.floor((diffSeconds % 3600) / 60)}m${diffSeconds % 60}s`
}

export function buildJobsTableRows(rows: JobLiveRow[], now: Date): JobsTableRowVM[] {
  return rows.map((row) => ({
    key: jobKey(row),
    jobId: row.job_id,
    owner: orDash(row.owner),
    jobType: orDash(row.job_type),
    group: orDash(row.group),
    host: orDash(row.host),
    startTime: row.job_start_time ? formatServerTimeLocal(row.job_start_time) : EMPTY_CELL,
    cpu: familyCell(row.cpu_sample_time, () => `${row.cpu_percent}%`),
    mem: familyCell(row.cpu_sample_time, () => `${row.mem_mb} MiB`),
    connections: familyCell(row.net_sample_time, () => String(row.connections)),
    duration: formatDurationSince(row.job_start_time, now),
  }))
}
