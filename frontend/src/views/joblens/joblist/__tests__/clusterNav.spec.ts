import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

import { resolveClusterQueryValue, resolveInitialCluster } from '../clusterNav'

describe('resolveClusterQueryValue', () => {
  it('字符串 query 值原样返回', () => {
    expect(resolveClusterQueryValue('c2')).toBe('c2')
    expect(resolveClusterQueryValue('')).toBe('')
  })

  it('数组取首个字符串值（route.query 类型 string | (string|null)[] | null）', () => {
    expect(resolveClusterQueryValue(['c1', 'c2'])).toBe('c1')
    expect(resolveClusterQueryValue([null, 'c2'])).toBe('c2') // 首个 null 被跳过
    expect(resolveClusterQueryValue([null])).toBe('')
    expect(resolveClusterQueryValue([])).toBe('')
  })

  it('null/非字符串安全返回空串', () => {
    expect(resolveClusterQueryValue(null)).toBe('')
    expect(resolveClusterQueryValue(undefined)).toBe('')
    expect(resolveClusterQueryValue(42)).toBe('')
    expect(resolveClusterQueryValue({ cluster: 'c1' })).toBe('')
  })
})

describe('resolveInitialCluster', () => {
  const available = ['c1', 'c2']

  it('有效请求值原样采用（第一次查询请求前生效）', () => {
    expect(resolveInitialCluster('c2', available)).toBe('c2')
    expect(resolveInitialCluster('c1', available)).toBe('c1')
  })

  it('无效值安全回退空串（调用方维持默认首集群）', () => {
    expect(resolveInitialCluster('ghost', available)).toBe('')
    expect(resolveInitialCluster('', available)).toBe('')
  })

  it('集群列表为空时一律回退空串', () => {
    expect(resolveInitialCluster('c1', [])).toBe('')
  })
})

// ---- 页面接线（.vue 无法在 node 测试环境 import，按仓库惯例源级断言钉住装配点；
// 真实首请求行为（总览 B → 列表 B / 刷新 B）由浏览器阶段验收）----

describe('joblist index.vue 集群导航接线（F6 源级断言）', () => {
  function readSource(relative: string): string {
    return readFileSync(fileURLToPath(new URL(relative, import.meta.url)), 'utf8')
  }

  it('vue-router 接线与纯函数消费', () => {
    const source = readSource('../index.vue')
    expect(source).toContain("import { useRoute, useRouter } from 'vue-router'")
    expect(source).toMatch(/const route = useRoute\(\)/)
    expect(source).toMatch(/const router = useRouter\(\)/)
    expect(source).toMatch(/resolveClusterQueryValue\(route\.query\.cluster\)/) // 读取 URL
    expect(source).toMatch(/resolveInitialCluster\(/) // 校验后采用
  })

  it('初选在首拉前生效；同页 query-only 变化回读且不自激循环', () => {
    const source = readSource('../index.vue')
    // 初选：fetchClusters 之后、fetchUserGroups/fetchData 之前（第一次请求即保持）
    const mountedStart = source.indexOf('onMounted(async')
    const mountedBody = source.slice(mountedStart, source.indexOf('onBeforeUnmount', mountedStart))
    expect(mountedBody).toMatch(/await fetchClusters\(\)/)
    expect(mountedBody).toMatch(/resolveInitialCluster/)
    expect(mountedBody.indexOf('resolveInitialCluster')).toBeGreaterThan(mountedBody.indexOf('await fetchClusters()'))
    expect(mountedBody.indexOf('resolveInitialCluster')).toBeLessThan(mountedBody.indexOf('await fetchData()'))
    // 同页 query-only 变化/返回恢复：watch route.query.cluster 回读；值一致即 no-op（防自激）
    expect(source).toMatch(/watch\(\(\) => route\.query\.cluster/)
    expect(source).toMatch(/requested === selectedCluster\.value/)
  })

  it('下拉切换回写 URL（replace）并共用 switchCluster；旧列表/live 在途失效', () => {
    const source = readSource('../index.vue')
    expect(source).toMatch(/router\.replace\(\{ query: \{ \.\.\.route\.query, cluster: selectedCluster\.value \}\s*\}\)/)
    expect(source).toMatch(/function switchCluster\(\)/) // 切换路径唯一（下拉与 watcher 共用）
    expect(source).toMatch(/switchCluster\(\)/)
    // 切换即清空旧数据并触发新请求（守卫 invalidate 使旧在途响应失效）
    expect(source).toMatch(/currentPageJobs\.value = \[\]/)
    expect(source).toMatch(/liveRows\.value = \[\]/)
    expect(source).toMatch(/fetchUserGroups\(\)\n\s*fetchData\(\)/)
  })

  it('fix1 必修5 接线：switchCluster/卸载即失效在途请求（守卫真实行为见 requestGuards.spec）', () => {
    const source = readSource('../index.vue')
    expect(source).toContain("import { createRequestGuard } from './requestGuards'")
    expect(source).toMatch(/const liveGuard = createRequestGuard\(\)/)
    // switchCluster 入口处同步失效（不等新列表成功才失效 live）
    const switchBody = source.slice(source.indexOf('function switchCluster'), source.indexOf('function handleClusterChange'))
    expect(switchBody).toMatch(/listGuard\.invalidate\(\)/)
    expect(switchBody).toMatch(/userGroupGuard\.invalidate\(\)/)
    expect(switchBody).toMatch(/liveGuard\.invalidate\(\)/)
    // 卸载同样失效全部在途
    const unmountBody = source.slice(source.indexOf('onBeforeUnmount'))
    expect(unmountBody).toMatch(/listGuard\.invalidate\(\)/)
    expect(unmountBody).toMatch(/liveGuard\.invalidate\(\)/)
  })
})
