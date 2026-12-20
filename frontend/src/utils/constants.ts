/**
 * 全局常量定义
 *
 * 包含状态颜色映射、分页默认值、刷新间隔等。
 */

// ============================================================
// 作业状态颜色映射
// ============================================================

/** 作业状态码 → 颜色映射（用于图表和标签） */
export const JOB_STATUS_COLORS: Record<string, string> = {
  // 数字状态码
  '1': '#e6a23c', // 空闲 - 橙色（与 IDLE 一致）
  '2': '#67c23a', // 运行中 - 绿色（与 RUNNING 一致）
  '3': '#f56c6c', // 已移除 - 红色
  '4': '#67c23a', // 已完成 - 绿色（与 COMPLETED 一致）
  '5': '#409eff', // 挂起 - 蓝色（与 HOLDING 一致）
  '6': '#f56c6c', // 终止 - 红色
  // 字符串状态码
  RUNNING: '#67c23a',    // 运行中 - 绿色
  IDLE: '#e6a23c',       // 空闲 - 橙色
  HOLDING: '#409eff',    // 挂起 - 蓝色
  OTHER: '#909399',      // 其他 - 灰色
  COMPLETED: '#67c23a',  // 已完成 - 绿色
}

/** 作业状态码 → 文本映射 */
export const JOB_STATUS_TEXT: Record<string, string> = {
  '1': 'Idle',
  '2': 'Running',
  '3': 'Removed',
  '4': 'Completed',
  '5': 'Held',
  '6': 'Terminated',
}

/** 作业状态码 → Element Plus Tag 类型映射 */
export const JOB_STATUS_TAG_TYPE: Record<string, string> = {
  // 数字状态码
  '1': 'warning',  // 空闲
  '2': 'success',  // 运行中
  '3': 'danger',   // 已移除
  '4': 'success',  // 已完成
  '5': 'primary',  // 挂起
  '6': 'danger',   // 终止
  // 字符串状态码
  RUNNING: 'success',
  IDLE: 'warning',
  HOLDING: 'primary',
  OTHER: 'info',
  COMPLETED: 'success',
}

// ============================================================
// 分页默认值
// ============================================================

/** 默认每页条数 */
export const DEFAULT_PAGE_SIZE = 20

/** 分页大小选项 */
export const PAGE_SIZE_OPTIONS = [10, 20, 50, 100]

/** 默认当前页码 */
export const DEFAULT_PAGE = 1

// ============================================================
// 刷新间隔 (毫秒)
// ============================================================

/** 作业列表自动刷新间隔（30 秒） */
export const JOB_LIST_REFRESH_INTERVAL = 30_000

/** 监控数据实时刷新间隔（5 秒） */
export const MONITOR_DATA_REFRESH_INTERVAL = 5_000

/** 集群/服务列表刷新间隔（60 秒） */
export const CLUSTER_REFRESH_INTERVAL = 60_000

// ============================================================
// 请求超时
// ============================================================

/** 标准 API 请求超时（60 秒） */
export const API_TIMEOUT = 60_000

/** 长时间查询超时（120 秒） */
export const LONG_QUERY_TIMEOUT = 120_000

// ============================================================
// 图表配置
// ============================================================

/** ECharts 默认颜色主题 */
export const CHART_DEFAULT_COLORS = [
  '#5470c6',
  '#91cc75',
  '#fac858',
  '#ee6666',
  '#73c0de',
  '#3ba272',
  '#fc8452',
  '#9a60b4',
  '#ea7ccc',
]

/** 图表默认网格配置 */
export const CHART_DEFAULT_GRID = {
  top: 60,
  right: 20,
  bottom: 40,
  left: 60,
}

/** 日志缩放级别对应的单位 */
export const BYTE_UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']

// ============================================================
// 路由路径
// ============================================================

/** 登录页面路径 */
export const LOGIN_PATH = '/login'

/** 登录重定向基础路径 */
export const AUTH_START_PATH = '/auth/external/start'

/** 公开路由（不需要认证） */
export const PUBLIC_ROUTES = ['/login', '/error/401', '/error/404']

// ============================================================
// 认证相关
// ============================================================

/** 认证模式 */
export const AUTH_MODES = {
  DEV: 'dev',
  EXTERNAL_TICKET: 'external_ticket',
  LEGACY_COMPAT: 'legacy_compat',
} as const

// ============================================================
// 存储键名
// ============================================================

/** localStorage 键名前缀（不用于存储凭证） */
export const STORAGE_PREFIX = 'joblens_'

/** 用户偏好存储键 */
export const STORAGE_KEYS = {
  /** 用户选择的集群 */
  CLUSTER: `${STORAGE_PREFIX}cluster`,
  /** 用户选择的用户组 */
  USER_GROUP: `${STORAGE_PREFIX}user_group`,
  /** 用户语言偏好 */
  LOCALE: `${STORAGE_PREFIX}locale`,
  /** 侧边栏折叠状态 */
  SIDEBAR_COLLAPSED: `${STORAGE_PREFIX}sidebar_collapsed`,
} as const