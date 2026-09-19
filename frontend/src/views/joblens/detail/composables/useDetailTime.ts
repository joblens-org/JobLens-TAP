import { computed, onScopeDispose, ref, watch } from 'vue'
import { liveTimeRange, MIN_SELECTION_SPAN_MS, type DetailTimeRange } from '@/domain/detailTime'
import { toISOWithTZ } from '@/domain/datetime'

export function useDetailTime(refresh: () => Promise<void>, cancel: () => void, jobStatus: () => string = () => '') {
  const automatic = ref(true)
  const range = ref<DetailTimeRange>(liveTimeRange(Date.now()))
  const pickerRange = computed<[string, string]>(() => [
    toISOWithTZ(new Date(range.value[0])).slice(0, 19),
    toISOWithTZ(new Date(range.value[1])).slice(0, 19),
  ])
  let start: number | undefined
  let monitorStart: number | undefined
  let monitorEnd: number | undefined
  /** 窗口模式：live 滚动最近一小时；full 从监控起点到当前/末点；manual 用户固定窗口。 */
  let mode: 'live' | 'full' | 'manual' = 'live'
  let timer: ReturnType<typeof setInterval> | undefined
  let busy = false

  watch(jobStatus, status => {
    if (status !== 'STOP') return
    automatic.value = false
    clearInterval(timer)
    timer = undefined
  }, { immediate: true, flush: 'sync' })

  /** 全范围窗口：RUNNING 右界到当前时间，STOP 到监控末点；缺少监控起点返回 null。 */
  function fullWindow(now: number): DetailTimeRange | null {
    if (monitorStart === undefined) return null
    const edge = jobStatus() === 'STOP' && monitorEnd !== undefined ? monitorEnd : now
    const end = Math.max(Math.floor(edge / 1000) * 1000, monitorStart + MIN_SELECTION_SPAN_MS)
    return [monitorStart, end]
  }

  function currentWindow(now: number): DetailTimeRange {
    return (mode === 'full' ? fullWindow(now) : null) ?? liveTimeRange(now, start)
  }

  function pause() {
    automatic.value = false
    clearInterval(timer)
    timer = undefined
    cancel()
  }

  async function tick() {
    if (!automatic.value || busy || document.hidden) return
    busy = true
    range.value = currentWindow(Date.now())
    try { await refresh() } finally { busy = false }
  }

  function startPolling() {
    clearInterval(timer)
    if (automatic.value) timer = setInterval(() => { void tick() }, 10000)
  }

  function initialize(jobStart?: number) {
    start = jobStart
    if (automatic.value) range.value = currentWindow(Date.now())
  }

  async function resume() {
    if (jobStatus() === 'STOP') return
    automatic.value = true
    range.value = currentWindow(Date.now())
    startPolling()
    await refresh()
  }

  async function select(value: [string, string] | null) {
    pause()
    if (!value) return
    mode = 'manual'
    range.value = [new Date(value[0]).getTime(), new Date(value[1]).getTime()]
    await refresh()
  }

  /** 更新监控首末样本时间（由 jobMonitorRange 归一化后传入），null 表示不可用。 */
  function setMonitorSpan(span: DetailTimeRange | null) {
    monitorStart = span ? span[0] : undefined
    monitorEnd = span ? span[1] : undefined
  }

  /** 用户点击“全范围”：切到 full 模式并立即应用；缺少监控起点时不动作。 */
  function armFullRange(): boolean {
    const next = fullWindow(Date.now())
    if (!next) return false
    mode = 'full'
    range.value = next
    return true
  }

  /** STOP 自动自适应：manual（用户选过窗口）拒绝；其余切到监控首末固定窗口。 */
  function applyAutoSpan(): boolean {
    if (mode === 'manual' || monitorStart === undefined || monitorEnd === undefined) return false
    mode = 'full'
    range.value = [monitorStart, Math.max(monitorEnd, monitorStart + MIN_SELECTION_SPAN_MS)]
    return true
  }

  onScopeDispose(() => clearInterval(timer))
  return { automatic, range, pickerRange, pause, resume, select, initialize, startPolling, setMonitorSpan, armFullRange, applyAutoSpan }
}
