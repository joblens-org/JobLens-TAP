/**
 * useClock - 实时时钟 + 作业运行时长计时。
 *
 * 管理两个 1s 定时器：实时时钟（currentTime）与作业运行时长（写回 jobInfo.runtime）。
 * onUnmounted 自动清理，调用方无需手动管理定时器。
 */
import { ref, onUnmounted } from 'vue'
import { parseServerTime } from '@/domain/datetime'

/** 计算作业运行时长文案，如 "1h02m03s" */
export function formatJobRuntime(startTime: string | null): string {
  if (!startTime) return '-'
  const start = parseServerTime(startTime)
  if (!start) return '-'
  const diff = Math.floor((Date.now() - start.getTime()) / 1000)
  const padZero = (num: number) => num.toString().padStart(2, '0')
  if (diff < 60) return `${diff}s`
  if (diff < 3600) return `${Math.floor(diff / 60)}m${padZero(diff % 60)}s`
  if (diff < 86400)
    return `${Math.floor(diff / 3600)}h${padZero(Math.floor((diff % 3600) / 60))}m${padZero(Math.floor((diff % 3600) % 60))}s`
  return `${Math.floor(diff / 86400)}d${padZero(Math.floor((diff % 86400) / 3600))}h${padZero(Math.floor((diff % 3600) / 60))}m${padZero(Math.floor(diff % 60))}s`
}

interface RuntimeTarget {
  runtime: string | null
  startTime: string | null
}

export function useClock(jobInfo: RuntimeTarget) {
  const currentTime = ref('')
  let clockTimer: ReturnType<typeof setInterval> | null = null
  let runtimeTimer: ReturnType<typeof setInterval> | null = null

  function updateTime() {
    const now = new Date()
    const pad = (n: number) => String(n).padStart(2, '0')
    currentTime.value =
      `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())} ` +
      `${pad(now.getHours())}:${pad(now.getMinutes())}:${pad(now.getSeconds())}`
  }

  function startClock() {
    updateTime()
    clockTimer = setInterval(updateTime, 1000)
  }

  function startJobRuntimeClock() {
    jobInfo.runtime = formatJobRuntime(jobInfo.startTime)
    if (runtimeTimer) clearInterval(runtimeTimer)
    runtimeTimer = setInterval(() => {
      jobInfo.runtime = formatJobRuntime(jobInfo.startTime)
    }, 1000)
  }

  onUnmounted(() => {
    if (clockTimer) clearInterval(clockTimer)
    if (runtimeTimer) clearInterval(runtimeTimer)
  })

  return { currentTime, startClock, startJobRuntimeClock }
}
