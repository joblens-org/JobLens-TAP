/**
 * 渲染任务逐帧调度器：同一批提交的重绘按帧时间预算摊开，避免多图在同一帧集中重绘造成长帧。
 * 任务内部自行判断图表实例存活，组件卸载后仍在队列中的任务执行即 no-op。
 */
type RenderJob = () => void

const queue: RenderJob[] = []
let frameId: number | null = null

/** 单帧 JS 预算（毫秒）：给浏览器留出剩余帧时间，超出即把后续任务延到下一帧。 */
const FRAME_BUDGET_MS = 8

function currentTime(): number {
  return typeof performance !== 'undefined' ? performance.now() : Date.now()
}

function pump(): void {
  frameId = null
  const started = currentTime()
  while (queue.length > 0) {
    const job = queue.shift()
    try {
      job?.()
    } catch (error) {
      console.error('[renderScheduler] render job failed', error)
    }
    if (currentTime() - started >= FRAME_BUDGET_MS) break
  }
  if (queue.length > 0) frameId = requestAnimationFrame(pump)
}

export function scheduleRender(job: RenderJob): void {
  if (typeof requestAnimationFrame === 'undefined') {
    job()
    return
  }
  queue.push(job)
  if (frameId === null) frameId = requestAnimationFrame(pump)
}
