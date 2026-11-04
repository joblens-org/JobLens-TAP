/**
 * joblist 集群导航纯函数（F6，review #9）：URL ?cluster= 的读取与校验。
 * 无 Vue/router 依赖，node 环境可测；页面接线见同目录 index.vue（浏览器阶段另行验收首请求）。
 */

/** route.query.cluster 归一：string 原值；(string|null)[] 取首个字符串；其他 → '' */
export function resolveClusterQueryValue(raw: unknown): string {
  if (typeof raw === 'string') return raw
  if (Array.isArray(raw)) {
    for (const item of raw) {
      if (typeof item === 'string') return item
    }
  }
  return ''
}

/**
 * 初选解析：请求值存在于可用集群列表 → 原样采用（须在第一次 query_job/live 请求前生效）；
 * 缺失/无效值 → ''（调用方安全回退默认首集群，不改写 URL）。
 */
export function resolveInitialCluster(requested: string, availableNames: readonly string[]): string {
  if (!requested) return ''
  return availableNames.includes(requested) ? requested : ''
}
