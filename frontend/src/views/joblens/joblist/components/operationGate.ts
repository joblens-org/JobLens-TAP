/**
 * serviceGate — Operation 列的服务健康门四态判定（纯函数，供 RunningJobTable 装配）。
 *
 * 区分三类「按钮不可用」，避免把「还没查完」误表达成「超出监控范围」：
 * - checking：服务列表加载中（pending），节点是否在采集范围尚不可知；
 * - unavailable：服务列表加载失败（依赖故障，可通过刷新重试）；
 * - out：列表已就绪但节点不在范围内（或行本身非 RUNNING / 无节点，恒不可监视）；
 * - pass：节点在范围内，继续走 jobStatusMap 的监视状态分支。
 */
export type ServicesState = 'pending' | 'ready' | 'error'

export type ServiceGate = 'checking' | 'unavailable' | 'out' | 'pass'

export function serviceGate(
  row: { jobStatus?: string; JobNodeList?: string },
  servicesState: ServicesState,
  serviceSet: Set<string>,
  hostOf: (nodeList: string) => string,
): ServiceGate {
  if (row.jobStatus !== 'RUNNING' || !row.JobNodeList) return 'out'
  if (servicesState === 'pending') return 'checking'
  if (servicesState === 'error') return 'unavailable'
  return serviceSet.has(hostOf(row.JobNodeList)) ? 'pass' : 'out'
}
