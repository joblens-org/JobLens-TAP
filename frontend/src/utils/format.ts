/**
 * 格式化工具函数
 *
 * 包含从 legacy utils.js 迁移的全部函数，以及新增的 TypeScript 工具函数。
 *
 * 来源: /home/nowzycc/code/inkfront-code/ui/src/views/screen/joblens/utils.js
 */

import { parseServerTime } from '@/domain/datetime'

// ============================================================
// 树形结构节点类型
// ============================================================

/** 文件树节点 */
export interface TreeNode {
  name: string
  type: 'file' | 'folder'
  path: string
  isOpen: boolean
  children: TreeNode[]
}

// ============================================================
// 从 legacy utils.js 迁移的函数
// ============================================================

/**
 * 将文件路径数组转换为树形结构
 *
 * 对路径去重，构建文件夹/文件树，并将文件夹排在文件前面。
 *
 * @param paths - 文件路径数组，如 ["/dir/file.txt", "/dir/sub/file2.txt"]
 * @returns 树形结构根节点数组
 */
export function convertPathsToTree(paths: string[]): TreeNode[] {
  const root: TreeNode[] = []
  const uniquePaths = [...new Set(paths)].filter(p => p)

  uniquePaths.forEach(path => {
    const parts = path.split('/').filter(part => part !== '')
    let currentLevel = root

    parts.forEach((part, index) => {
      let existingNode = currentLevel.find(item => item.name === part)
      const isFile = index === parts.length - 1

      if (existingNode) {
        currentLevel = existingNode.children
      } else {
        const newNode: TreeNode = {
          name: part,
          type: isFile ? 'file' : 'folder',
          path: path,
          isOpen: false,
          children: []
        }
        currentLevel.push(newNode)
        currentLevel = newNode.children
      }
    })
  })

  const sortTree = (list: TreeNode[]): void => {
    list.sort((a, _b) => (a.type === 'folder' ? -1 : 1))
    list.forEach(item => {
      if (item.children.length > 0) sortTree(item.children)
    })
  }
  sortTree(root)
  return root
}

/**
 * 格式化 ISO 时间字符串，去掉时区信息
 *
 * "2025-01-01T12:00:00+08:00" → "2025-01-01 12:00:00"
 *
 * @param isoStr - ISO 时间字符串
 * @returns 格式化后的时间字符串
 */
export function formatKeepTimezone(isoStr: string): string {
  if (!isoStr) return ''
  const [datePart, timeWithTz] = isoStr.split('T')
  if (!timeWithTz) return datePart
  const timePart = timeWithTz.split(/[-+]/)[0]
  return `${datePart} ${timePart}`
}

/**
 * 将数组中 null 值替换为 0
 *
 * @param arr - 数值数组
 * @returns 替换后的数组
 */
export function dataFormatNull20(arr: any[]): number[] {
  if (!Array.isArray(arr)) return []
  return arr.map(item => (item === null ? 0 : item))
}

/**
 * 获取数组绝对值的最大对数级别（以 1024 为底）
 *
 * 用于确定数据缩放级别，如内存/磁盘大小自动选择合适单位。
 *
 * @param arr - 数值数组
 * @returns 最大对数级别
 */
export function maxLog1024(arr: number[]): number {
  if (!Array.isArray(arr)) return 0
  const len = arr.length
  if (len === 0) return 0
  let maxVal = Math.abs(arr[0])
  for (let i = 1; i < len; i++) {
    const val = Math.abs(arr[i])
    if (val > maxVal) maxVal = val
  }
  let count = 0
  while (maxVal >= 1024) {
    maxVal /= 1024
    count++
  }
  return count
}

/**
 * 将数组每个元素除以 1024^count
 *
 * 同时返回缩放后的数组和缩放级别。
 *
 * @param arr - 数值数组
 * @returns { array: 缩放后的数组, count: 缩放级别 }
 */
export function scaleDownBy1024(arr: (number | null)[]): { array: (number | null)[]; count: number } {
  if (!Array.isArray(arr)) return { array: [], count: 0 }
  const len = arr.length
  if (len === 0) return { array: [], count: 0 }
  let maxVal = Math.abs(arr[0] ?? 0)
  for (let i = 1; i < len; i++) {
    const val = Math.abs(arr[i] ?? 0)
    if (val > maxVal) maxVal = val
  }
  let count = 0
  while (maxVal >= 1024) {
    maxVal /= 1024
    count++
  }
  if (count === 0) return { array: [...arr], count }
  const divisor = 1024 ** count
  return { array: arr.map(item => (item == null ? item : item / divisor)), count }
}

/**
 * 将数组每个元素除以 1024^power
 *
 * @param arr - 数值数组
 * @param power - 缩放幂次
 * @returns 缩放后的数组
 */
export function scaleDownByPower(arr: (number | null)[], power: number): (number | null)[] {
  if (!Array.isArray(arr)) return []
  const len = arr.length
  if (len === 0) return []
  if (power === 0) return [...arr]
  const multiplier = 1 / 1024 ** power
  return arr.map(item => (item == null ? item : item * multiplier))
}

/**
 * 根据对数级别获取字节单位字符串
 *
 * @param logCount - 对数级别 (0=B, 1=KB, 2=MB, ...)
 * @returns 单位字符串
 */
export function formatBytes(logCount: number): string {
  const sizes = ['B', 'KB', 'MB', 'GB', 'TB']
  return sizes[logCount] || ''
}

/**
 * 计算持续时间
 *
 * 支持两种输入:
 * - 数字（秒数差值）
 * - 日期字符串（计算距今为止的持续时长）
 *
 * @param input - 秒数或日期字符串
 * @returns 格式化后的时长字符串，如 "1d2h3m4s"
 */
export function calculateDuration(input: number | string): string {
  if (!input && input !== 0) return '-'
  let diff: number
  if (typeof input === 'number' || !isNaN(Number(input))) {
    diff = Number(input)
  } else {
    const parsed = parseServerTime(input)
    if (!parsed) return '-'
    diff = Math.floor((Date.now() - parsed.getTime()) / 1000)
  }
  if (diff < 60) return `${diff}s`
  if (diff < 3600) return `${Math.floor(diff / 60)}m${diff % 60}s`
  if (diff < 86400) {
    return `${Math.floor(diff / 3600)}h${Math.floor((diff % 3600) / 60)}m${Math.floor((diff % 3600) % 60)}s`
  }
  return `${Math.floor(diff / 86400)}d${Math.floor((diff % 86400) / 3600)}h${Math.floor((diff % 3600) / 60)}m${Math.floor(diff % 60)}s`
}

// ============================================================
// 新增工具函数
// ============================================================

/** 作业状态类型 */
export type JobStatusType = 'success' | 'warning' | 'danger' | 'info' | 'primary'

/**
 * 根据作业状态码返回状态类型
 *
 * 同时支持字符串状态（RUNNING/IDLE/HOLDING/OTHER/COMPLETED）和数字状态码（1-6）。
 * 颜色语义与统计卡片 JobStatsCards 保持一致:
 *   运行中=绿色(success) 空闲=橙色(warning) 挂起=蓝色(primary) 其他=灰色(info) 已完成=绿色(success)
 *
 * @param status - 作业状态码（字符串如 'RUNNING' 或数字如 2）
 * @returns 状态类型
 */
export function getStatusType(status: string | number): JobStatusType {
  // 字符串状态码
  const strMap: Record<string, JobStatusType> = {
    RUNNING: 'success',   // 运行中 — 绿色
    IDLE: 'warning',      // 空闲 — 橙色
    HOLDING: 'primary',   // 挂起 — 蓝色
    OTHER: 'info',        // 其他 — 灰色
    COMPLETED: 'success', // 已完成 — 绿色
  }
  // 数字状态码
  const numMap: Record<string, JobStatusType> = {
    '1': 'warning',  // 空闲 — 与 IDLE 橙色一致
    '2': 'success',  // 运行中 — 与 RUNNING 绿色一致
    '3': 'danger',   // 已移除
    '4': 'success',  // 已完成 — 与 COMPLETED 绿色一致
    '5': 'primary',  // 挂起 — 与 HOLDING 蓝色一致
    '6': 'danger',   // 终止
  }
  const key = String(status)
  return strMap[key] || numMap[key] || 'info'
}

/**
 * 根据作业状态码返回状态文本
 *
 * @param status - 作业状态码
 * @returns 状态文本
 */
export function getStatusText(status: string | number): string {
  const textMap: Record<string, string> = {
    '1': 'Idle',
    '2': 'Running',
    '3': 'Removed',
    '4': 'Completed',
    '5': 'Held',
    '6': 'Terminated',
  }
  return textMap[String(status)] || 'Unknown'
}

/**
 * 格式化时间戳为可读时间
 *
 * @param timestamp - 时间戳（毫秒或秒）或 ISO 字符串
 * @param format - 格式类型: 'full' 完整日期时间, 'date' 仅日期, 'time' 仅时间
 * @returns 格式化后的时间字符串
 */
export function formatTime(
  timestamp: number | string,
  format: 'full' | 'date' | 'time' = 'full'
): string {
  if (!timestamp) return '-'

  let date: Date
  if (typeof timestamp === 'string') {
    date = new Date(timestamp)
  } else {
    // 如果是秒级时间戳（10 位），转为毫秒
    date = timestamp > 1e12 ? new Date(timestamp) : new Date(timestamp * 1000)
  }

  if (isNaN(date.getTime())) return '-'

  const year = date.getFullYear()
  const month = String(date.getMonth() + 1).padStart(2, '0')
  const day = String(date.getDate()).padStart(2, '0')
  const hours = String(date.getHours()).padStart(2, '0')
  const minutes = String(date.getMinutes()).padStart(2, '0')
  const seconds = String(date.getSeconds()).padStart(2, '0')

  switch (format) {
    case 'date':
      return `${year}-${month}-${day}`
    case 'time':
      return `${hours}:${minutes}:${seconds}`
    case 'full':
    default:
      return `${year}-${month}-${day} ${hours}:${minutes}:${seconds}`
  }
}

export function formatChartTooltipValue(value: unknown): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '-'
  if (Number.isInteger(value)) return String(value)
  return value.toFixed(3).replace(/\.?(0+)$/, '')
}

/**
 * 获取主机名短名称
 *
 * "slot1@node123.example.com" → "node123"
 *
 * @param hostname - 完整主机名
 * @returns 短主机名
 */
export function getShortHostname(hostname: string): string {
  if (!hostname) return '-'

  // 提取 @ 后面的部分
  let name = hostname.includes('@') ? hostname.split('@')[1] : hostname

  // 去掉域名部分
  name = name.split('.')[0]

  return name || hostname
}

/**
 * 截断文本
 *
 * @param text - 原始文本
 * @param maxLength - 最大长度
 * @param suffix - 截断后缀
 * @returns 截断后的文本
 */
export function truncateText(text: string, maxLength: number = 20, suffix: string = '...'): string {
  if (!text) return ''
  if (text.length <= maxLength) return text
  return text.slice(0, maxLength - suffix.length) + suffix
}
