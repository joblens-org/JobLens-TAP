/**
 * 前端功能开关。
 *
 * 「资源与作业总览」尚未调试完成：生产构建默认屏蔽其入口（用户菜单项与
 * /joblens/admin/overview 路由），开发/联调环境保持开放以便继续调试。
 * 需要临时放开或强制关闭时，用构建变量 VITE_ADMIN_OVERVIEW_ENABLED=true/false 显式覆盖。
 */

/**
 * 解析开关取值：显式覆盖优先（仅 'true' 视为开启），否则非生产环境开启、生产环境屏蔽。
 * 抽成纯函数便于单测，不依赖 import.meta.env。
 */
export function resolveAdminOverviewEnabled(override: string | undefined | null, isProd: boolean): boolean {
  if (override != null && override !== '') return override === 'true'
  return !isProd
}

/** 资源与作业总览入口是否开放。 */
export const adminOverviewEnabled = resolveAdminOverviewEnabled(
  import.meta.env.VITE_ADMIN_OVERVIEW_ENABLED,
  import.meta.env.PROD
)
