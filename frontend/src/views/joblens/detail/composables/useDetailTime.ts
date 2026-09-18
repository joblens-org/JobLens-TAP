import { computed, onScopeDispose, ref, watch } from 'vue'
import { liveTimeRange, type DetailTimeRange } from '@/domain/detailTime'
import { toISOWithTZ } from '@/domain/datetime'

export function useDetailTime(refresh: () => Promise<void>, cancel: () => void, jobStatus: () => string = () => '') {
  const automatic = ref(true)
  const range = ref<DetailTimeRange>(liveTimeRange(Date.now()))
  const pickerRange = computed<[string, string]>(() => [
    toISOWithTZ(new Date(range.value[0])).slice(0, 19),
    toISOWithTZ(new Date(range.value[1])).slice(0, 19),
  ])
  let start: number | undefined
  let timer: ReturnType<typeof setInterval> | undefined
  let busy = false

  watch(jobStatus, status => {
    if (status !== 'STOP') return
    automatic.value = false
    clearInterval(timer)
    timer = undefined
  }, { immediate: true, flush: 'sync' })

  function pause() {
    automatic.value = false
    clearInterval(timer)
    timer = undefined
    cancel()
  }

  async function tick() {
    if (!automatic.value || busy || document.hidden) return
    busy = true
    range.value = liveTimeRange(Date.now(), start)
    try { await refresh() } finally { busy = false }
  }

  function startPolling() {
    clearInterval(timer)
    if (automatic.value) timer = setInterval(() => { void tick() }, 10000)
  }

  function initialize(jobStart?: number) {
    start = jobStart
    if (automatic.value) range.value = liveTimeRange(Date.now(), start)
  }

  async function resume() {
    if (jobStatus() === 'STOP') return
    automatic.value = true
    range.value = liveTimeRange(Date.now(), start)
    startPolling()
    await refresh()
  }

  async function select(value: [string, string] | null) {
    pause()
    if (!value) return
    range.value = [new Date(value[0]).getTime(), new Date(value[1]).getTime()]
    await refresh()
  }

  onScopeDispose(() => clearInterval(timer))
  return { automatic, range, pickerRange, pause, resume, select, initialize, startPolling }
}
