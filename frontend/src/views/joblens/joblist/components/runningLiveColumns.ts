/**
 * runningLiveColumns - joblist 运行作业表实时资源列的展示规则（纯函数，族有效性在此落地）。
 *
 * 字段名适配（不得预统一）：query_job 调度器行的键是 jobId/_cluster_tag（_cluster_tag
 * 由后端注入），live 行的键是 job_id/cluster_tag。合并按 JSON 复合键配对：
 * schedulerJobKey(调度器行) === jobKey(live 行)，双 tag 同 jobid 是两个不同作业。
 * 族有效性同 overview jobsTableRows：cpu_percent/mem_mb 属 cpumem 族按 cpu_sample_time
 * 非空展示，connections 属 net 族按 net_sample_time 非空展示；无样本显示 '—'，
 * 实测 0 显示 0。
 */
import { jobKey, type JobLiveRow } from '@/api/joblens'
import { formatDurationSince } from '@/domain/datetime'

/** 缺失族/缺字段的占位符（与 overview jobsTableRows 同值同义） */
export const EMPTY_CELL = '—'

/** query_job 调度器行参与合并/时长计算所需的最小形状（真实键名，与 live 行键名不同） */
export interface SchedulerJobRow {
  jobId?: string
  jobStartTime?: string
  _cluster_tag?: string
}

/** 调度器行复合键：键名与 live 行不同（jobId/_cluster_tag），禁止直接用 jobKey */
export function schedulerJobKey(row: SchedulerJobRow): string {
  return JSON.stringify([row._cluster_tag, row.jobId])
}

/** live 行按复合键建索引：每次轮询/翻页整表重建，行查找 O(1) */
export function buildLiveLookup(liveRows: JobLiveRow[]): Map<string, JobLiveRow> {
  return new Map(liveRows.map(row => [jobKey(row), row]))
}

/** 复合键查找调度器行对应的 live 行；键对不上（旧数据无 _cluster_tag）→ undefined */
export function findLiveRow(liveByKey: Map<string, JobLiveRow>, job: SchedulerJobRow): JobLiveRow | undefined {
  return liveByKey.get(schedulerJobKey(job))
}

/** cpumem 族有效性：live 行存在且 cpu_sample_time 非空（后端无样本行回零值，不得误读实测 0） */
export function hasCpuSample(live: JobLiveRow | undefined): live is JobLiveRow {
  return !!live && live.cpu_sample_time.trim() !== ''
}

/** net 族有效性：live 行存在且 net_sample_time 非空 */
export function hasNetSample(live: JobLiveRow | undefined): live is JobLiveRow {
  return !!live && live.net_sample_time.trim() !== ''
}

/** CPU% 单元格：族有效才格式化；实测 0 → '0%' */
export function cpuCellText(live: JobLiveRow | undefined): string {
  return hasCpuSample(live) ? `${live.cpu_percent}%` : EMPTY_CELL
}

/** Mem (MB) 单元格：族有效性同 CPU（同属 cpumem 族）；单位在列头，单元格只放数值 */
export function memCellText(live: JobLiveRow | undefined): string {
  return hasCpuSample(live) ? `${live.mem_mb}` : EMPTY_CELL
}

/** 连接数单元格：net 族有效才格式化 */
export function connectionsCellText(live: JobLiveRow | undefined): string {
  return hasNetSample(live) ? `${live.connections}` : EMPTY_CELL
}

/** CPU% 着色 class：族有效才参与阈值，≥95 红 / ≥80 橙，其余不着色 */
export function cpuCellClass(live: JobLiveRow | undefined): string {
  if (!hasCpuSample(live)) return ''
  if (live.cpu_percent >= 95) return 'live-cpu-critical'
  if (live.cpu_percent >= 80) return 'live-cpu-warning'
  return ''
}

/** 运行时长单元格：调度器行 jobStartTime → now（起点缺失/不可解析 → '—'） */
export function durationCellText(job: SchedulerJobRow, now: Date): string {
  return formatDurationSince(job.jobStartTime, now)
}
