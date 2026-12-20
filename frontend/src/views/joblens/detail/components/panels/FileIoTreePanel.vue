<template>
  <!--
    FileIoTreePanel - 文件 IO 树浏览器面板(配置驱动)
    左侧:文件树(可搜索、可拖拽调整宽度)
    右侧:选中文件的新 VFS IO 监控(3 图 + 2 统计卡 + Total/PID 切换)
    输入 sectionData = job_io 段 = { timestamp, value: { read_speed, write_speed, fileIO, fileMeta, processes } }
      - fileIO 为 { [filePath]: { _total, [pid]: pidSeries } }
      - fileMeta 为 { [filePath]: { mount_point, fs_type, size } }
      - processes 为 { [pid]: { source, alive, ... } }
  -->
  <div class="file-io-tree-panel">
    <div class="file-tree-sidebar" :style="{ width: `${sidebarWidth}px` }">
      <div class="file-tree-title">Special File IO</div>

      <div class="file-tree-search">
        <el-input
          v-model="fileSearchText"
          placeholder="Search file paths..."
          clearable
          size="small"
        />
      </div>

      <div class="file-tree-scroll">
        <div v-if="filteredTreeData.length === 0 && fileSearchText" class="tree-search-empty">
          No files match "{{ fileSearchText }}"
        </div>
        <VirtualFileTree
          v-else-if="filteredTreeData.length > 0"
          :nodes="filteredTreeData"
          :selected-path="currentPath"
          @file-click="handleFileSelect"
        />
        <div v-else-if="treeData.length === 0" class="tree-search-empty">
          No file IO data available
        </div>
      </div>

      <div class="resize-handle" @mousedown="startResize" />
    </div>

    <div class="file-tree-main">
      <div v-if="!currentPath || !hasData" class="empty-state">
        <el-empty description="Please select a file to view IO data..." />
      </div>

      <div v-else class="monitor-container">
        <div class="file-meta-bar">
          <span class="file-meta-path" :title="currentPath">{{ currentPath }}</span>
          <span class="file-meta-item">{{ currentFileMetaText }}</span>
        </div>

        <el-tabs
          v-model="activePid"
          type="card"
          class="custom-tabs"
        >
          <el-tab-pane
            v-for="pid in pidTabList"
            :key="pid"
            :name="pid"
          >
            <template #label>
              <span class="pid-tab-label">
                {{ pidLabel(pid) }}
                <el-tag v-if="isEphemeralPid(pid)" size="small" type="warning" effect="plain">
                  ephemeral
                </el-tag>
              </span>
            </template>
          </el-tab-pane>
        </el-tabs>

        <div class="data-dashboard">
          <div class="stats-row">
            <div class="stat-card">
              <div class="stat-card-header">{{ firstStatTitle }}</div>
              <div class="stat-value text-green">{{ firstStatValue }}</div>
            </div>
            <div class="stat-card">
              <div class="stat-card-header">{{ secondStatTitle }}</div>
              <div class="stat-value text-green">{{ secondStatValue }}</div>
            </div>
          </div>

          <div class="charts-grid">
            <div v-for="(cfg, idx) in chartConfigs" :key="cfg.field" class="chart-cell">
              <div class="chart-cell-title">
                {{ cfg.name }} <span class="chart-unit">{{ fileUnitText[idx] }}</span>
              </div>
              <div v-if="cfg.field === 'syscalls' && !hasSyscallData" class="chart-placeholder">
                No syscall data for this process
              </div>
              <EchartsLine v-else :option="chartOptions[idx]" height="100%" />
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, watch, onUnmounted } from 'vue'
import { ElEmpty, ElInput, ElTabs, ElTabPane, ElTag } from 'element-plus'
import type { EChartsOption } from 'echarts'
import EchartsLine from '@/components/EchartsLine.vue'
import VirtualFileTree from './VirtualFileTree.vue'
import type { TreeNode } from '@/utils/format'
import {
  convertPathsToTree,
  maxLog1024,
  scaleDownByPower,
  formatBytes,
  formatChartTooltipValue,
} from '@/utils/format'
import { CHART_DEFAULT_COLORS } from '@/utils/constants'
import type { PanelConfig } from '@/api/joblens'
import { hasAnyValue, latestNonNull, latestSnapshot } from '@/domain/representation'

const TOTAL_PID = '_total'

// ---- Props 定义(与 LinePanel/GpuPanel 一致契约)----
const props = defineProps<{
  panel: PanelConfig
  sectionData: unknown
}>()

// ---- 类型定义 ----
// v2 bucket：fileIO/processes 为桶内最后样本快照，数组容忍 null 缺桶。
interface TotalIoSeries {
  timestamp: string[]
  rchar: (number | null)[]
  wchar: (number | null)[]
  syscr: (number | null)[]
  syscw: (number | null)[]
  rchar_speed: (number | null)[]
  wchar_speed: (number | null)[]
}

interface PidIoSeries {
  timestamp: string[]
  rchar: (number | null)[]
  wchar: (number | null)[]
  rchar_speed: (number | null)[]
  wchar_speed: (number | null)[]
}

type FileIoEntry = {
  _total: TotalIoSeries
} & Record<string, TotalIoSeries | PidIoSeries>

interface FileMeta {
  mount_point: string
  fs_type: string
  size: number
}

interface ProcessIoSeries {
  timestamp: string[]
  source: (string | null)[]
  alive: (boolean | null)[]
  rchar: (number | null)[]
  wchar: (number | null)[]
  rchar_speed: (number | null)[]
  wchar_speed: (number | null)[]
}

interface JobIoSectionData {
  timestamp: string[]
  value: {
    read_speed: (number | null)[]
    write_speed: (number | null)[]
    read_iops: (number | null)[]
    write_iops: (number | null)[]
    read_bytes_total: (number | null)[]
    write_bytes_total: (number | null)[]
    fileIO: Record<string, FileIoEntry>
    fileMeta: Record<string, FileMeta>
    processes: Record<string, ProcessIoSeries>
  }
}

type ChartField = 'amount' | 'speed' | 'syscalls'
type SeriesKey = 'rchar' | 'wchar' | 'rchar_speed' | 'wchar_speed' | 'syscr' | 'syscw'

interface ChartConfig {
  field: ChartField
  name: string
  readKey: SeriesKey
  writeKey: SeriesKey
  unitKind: 'bytes' | 'bytes_per_sec' | 'count'
}

interface ChartBundle {
  options: EChartsOption[]
  units: string[]
}

// ---- 响应式状态 ----
const fileSearchText = ref('')
const sidebarWidth = ref(350)
const isResizing = ref(false)
const currentPath = ref('')
const activePid = ref(TOTAL_PID)
const pidTabList = ref<string[]>([])

// 拖拽事件处理器引用
let resizeMoveHandler: ((e: MouseEvent) => void) | null = null
let resizeUpHandler: (() => void) | null = null

// ---- 图表配置 ----
const chartConfigs: ChartConfig[] = [
  { field: 'amount', name: 'Read/Write Amount', readKey: 'rchar', writeKey: 'wchar', unitKind: 'bytes' },
  { field: 'speed', name: 'Read/Write Speed', readKey: 'rchar_speed', writeKey: 'wchar_speed', unitKind: 'bytes_per_sec' },
  { field: 'syscalls', name: 'Read/Write Syscalls', readKey: 'syscr', writeKey: 'syscw', unitKind: 'count' },
]

// ---- 计算属性 ----
const sectionValue = computed<JobIoSectionData['value'] | null>(() => {
  const section = props.sectionData as JobIoSectionData | undefined
  return section?.value ?? null
})

/** 从新契约 fileIO 键提取文件路径列表 */
const rawPaths = computed<string[]>(() => {
  return Object.keys(sectionValue.value?.fileIO ?? {}).sort((a, b) => a.localeCompare(b))
})

/** 从 sectionData 提取 fileIO 映射 */
const fileIoData = computed<Record<string, FileIoEntry>>(() => {
  return sectionValue.value?.fileIO ?? {}
})

const fileMetaData = computed<Record<string, FileMeta>>(() => {
  return sectionValue.value?.fileMeta ?? {}
})

const processData = computed<Record<string, ProcessIoSeries>>(() => {
  return sectionValue.value?.processes ?? {}
})

/** 将原始路径转换为树形结构 */
const treeData = computed<TreeNode[]>(() => convertPathsToTree(rawPaths.value))

/** 根据搜索文本过滤文件树 */
const filteredTreeData = computed<TreeNode[]>(() => {
  if (!fileSearchText.value) return treeData.value
  const query = fileSearchText.value.toLowerCase()
  const matched = rawPaths.value.filter(path => path.toLowerCase().includes(query))
  if (matched.length === 0) return []
  return convertPathsToTree(matched)
})

/** 当前选中路径是否在搜索过滤结果中可见 */
const isCurrentPathVisible = computed(() => {
  if (!fileSearchText.value || !currentPath.value) return true
  return currentPath.value.toLowerCase().includes(fileSearchText.value.toLowerCase())
})

/** 是否有数据(当前路径在 fileIO 中有记录) */
const hasData = computed(() => !!(currentPath.value && fileIoData.value[currentPath.value]))

const currentFileEntry = computed<FileIoEntry | null>(() => {
  if (!currentPath.value) return null
  return fileIoData.value[currentPath.value] ?? null
})

/** 当前 path+tab 对应的 IO 数据 */
const currentIoData = computed<TotalIoSeries | PidIoSeries | null>(() => {
  const fileEntry = currentFileEntry.value
  if (!fileEntry) return null
  return fileEntry[activePid.value] ?? fileEntry._total
})

const isTotalView = computed(() => activePid.value === TOTAL_PID)

const hasSyscallData = computed(() => {
  const ioData = currentIoData.value
  return isTotalView.value && hasNonEmptyNumberSeries(ioData, 'syscr') && hasNonEmptyNumberSeries(ioData, 'syscw')
})

const latestReadSyscalls = computed(() => latestValue(currentFileEntry.value?._total.syscr))
const latestWriteSyscalls = computed(() => latestValue(currentFileEntry.value?._total.syscw))
const latestReadBytes = computed(() => latestValue(currentIoData.value?.rchar))
const latestWriteBytes = computed(() => latestValue(currentIoData.value?.wchar))

const firstStatTitle = computed(() => (isTotalView.value ? 'Read Syscalls' : 'Read Bytes'))
const secondStatTitle = computed(() => (isTotalView.value ? 'Write Syscalls' : 'Write Bytes'))
const firstStatValue = computed(() => isTotalView.value ? formatCount(latestReadSyscalls.value) : formatRawBytes(latestReadBytes.value))
const secondStatValue = computed(() => isTotalView.value ? formatCount(latestWriteSyscalls.value) : formatRawBytes(latestWriteBytes.value))

const currentFileMetaText = computed(() => {
  const meta = currentPath.value ? fileMetaData.value[currentPath.value] : undefined
  if (!meta) return 'mount: - | fs: - | size: -'
  return `${meta.mount_point || '-'} | ${meta.fs_type || '-'} | ${formatRawBytes(meta.size)}`
})

/** 快照读数：取尾部第一个非 null 样本（桶缺样本不冒充 0），无样本显示 0。 */
function latestValue(values: readonly (number | null)[] | undefined): number {
  return latestSnapshot(values) ?? 0
}

function hasNonEmptyNumberSeries(ioData: TotalIoSeries | PidIoSeries | null, key: SeriesKey): boolean {
  const values = readSeries(ioData, key)
  return hasAnyValue(values)
}

function formatCount(value: number): string {
  return Number.isFinite(value) ? value.toLocaleString() : '0'
}

function formatRawBytes(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '0 B'
  const log = maxLog1024([value])
  const scaled = scaleDownByPower([value], log)[0] ?? 0
  return `${formatChartTooltipValue(scaled)} ${formatBytes(log)}`
}

function pidLabel(pid: string): string {
  if (pid === TOTAL_PID) return 'Total'
  const process = processData.value[pid]
  if (!process || process.alive.length === 0) return pid
  const alive = latestNonNull(process.alive.map(item => item ?? null))
  return alive === false ? `${pid} (exited)` : pid
}

function isEphemeralPid(pid: string): boolean {
  if (pid === TOTAL_PID) return false
  const process = processData.value[pid]
  if (!process || process.source.length === 0) return false
  return latestNonNull(process.source) === 'ephemeral'
}

function sortPidList(pids: string[]): string[] {
  return [...pids].sort((left, right) => Number(left) - Number(right))
}

/** 一次性计算 3 个图表的 option 与单位文本 */
const chartBundle = computed<ChartBundle>(() => {
  const ioData = currentIoData.value
  if (!ioData) return { options: [{}, {}, {}], units: ['', '', ''] }

  const options: EChartsOption[] = []
  const units: string[] = []

  for (const cfg of chartConfigs) {
    if (cfg.field === 'syscalls' && !hasSyscallData.value) {
      options.push({})
      units.push('')
      continue
    }

    const readValues = readSeries(ioData, cfg.readKey)
    const writeValues = readSeries(ioData, cfg.writeKey)
    const maxLog = cfg.unitKind === 'bytes' || cfg.unitKind === 'bytes_per_sec'
      ? Math.max(
          maxLog1024(readValues.filter((v): v is number => v !== null)),
          maxLog1024(writeValues.filter((v): v is number => v !== null)),
        )
      : 0
    const standardizedReadValues = scaleDownByPower(readValues, maxLog)
    const standardizedWriteValues = scaleDownByPower(writeValues, maxLog)
    const unit = unitText(cfg.unitKind, maxLog)
    const xAxisData = ioData.timestamp || []

    units.push(unit)
    options.push({
      color: CHART_DEFAULT_COLORS,
      tooltip: {
        trigger: 'axis',
        formatter: (params: unknown) => {
          const arr = Array.isArray(params) ? params : [params]
          const xLabel = readTooltipName(arr[0])
          const lines = arr.map(item => formatTooltipLine(item, unit))
          return [xLabel, ...lines].join('<br/>')
        },
      },
      xAxis: { type: 'category', data: xAxisData },
      yAxis: {
        type: 'value',
        min: 0,
        scale: false,
        name: unit,
        axisLine: { show: true, lineStyle: { color: 'var(--text-color-secondary)' } },
        axisTick: { show: true },
        splitLine: { show: true, lineStyle: { color: 'var(--border-color-lighter)' } },
      },
      legend: { data: ['Read', 'Write'] },
      series: [
        { id: `${cfg.field}:read`, name: 'Read', type: 'line', data: standardizedReadValues, smooth: true, showAllSymbol: true, symbolSize: 6 },
        { id: `${cfg.field}:write`, name: 'Write', type: 'line', data: standardizedWriteValues, smooth: true, showAllSymbol: true, symbolSize: 6 },
      ],
    })
  }

  return { options, units }
})

/** 3 个图表的 option 数组(声明式,随 currentIoData 响应式更新) */
const chartOptions = computed<EChartsOption[]>(() => chartBundle.value.options)

/** 图表单位文本 */
const fileUnitText = computed(() => chartBundle.value.units)

function readSeries(ioData: TotalIoSeries | PidIoSeries | null, key: SeriesKey): (number | null)[] {
  if (!ioData) return []
  switch (key) {
    case 'rchar':
      return ioData.rchar
    case 'wchar':
      return ioData.wchar
    case 'rchar_speed':
      return ioData.rchar_speed
    case 'wchar_speed':
      return ioData.wchar_speed
    case 'syscr':
      return 'syscr' in ioData ? ioData.syscr : []
    case 'syscw':
      return 'syscw' in ioData ? ioData.syscw : []
  }
}

function unitText(unitKind: ChartConfig['unitKind'], log: number): string {
  if (unitKind === 'bytes') return formatBytes(log)
  if (unitKind === 'bytes_per_sec') return `${formatBytes(log)}/Sec`
  return 'count'
}

function readTooltipName(item: unknown): string {
  if (item && typeof item === 'object' && 'name' in item) {
    const name = item.name
    return typeof name === 'string' ? name : ''
  }
  return ''
}

function formatTooltipLine(item: unknown, unit: string): string {
  if (!item || typeof item !== 'object') return ''
  const seriesName = 'seriesName' in item && typeof item.seriesName === 'string' ? item.seriesName : ''
  const value = 'value' in item && typeof item.value === 'number' ? item.value : 0
  const tail = unit ? ` ${unit}` : ''
  return `${seriesName}: ${formatChartTooltipValue(value)}${tail}`
}

// ---- 监听器 ----

/** 搜索文本变化时,若当前选中路径不在过滤结果中则重置 */
watch(fileSearchText, () => {
  if (fileSearchText.value && currentPath.value && !isCurrentPathVisible.value) {
    currentPath.value = ''
  }
})

/** 路径变化:初始化 PID 列表,默认选 Total */
watch(currentPath, (newPath) => {
  const fileEntry = newPath ? fileIoData.value[newPath] : undefined
  if (fileEntry) {
    const pids = sortPidList(Object.keys(fileEntry).filter(pid => pid !== TOTAL_PID))
    pidTabList.value = [TOTAL_PID, ...pids]
    activePid.value = TOTAL_PID
  } else {
    activePid.value = TOTAL_PID
    pidTabList.value = []
  }
})

/** 数据源变化:更新 PID 列表,保持或切换当前 PID */
watch(fileIoData, () => {
  const nextPath = currentPath.value && fileIoData.value[currentPath.value]
    ? currentPath.value
    : rawPaths.value.find(path => !!fileIoData.value[path]) || ''

  if (nextPath) {
    if (currentPath.value !== nextPath) {
      currentPath.value = nextPath
    }
    const pids = sortPidList(Object.keys(fileIoData.value[nextPath]).filter(pid => pid !== TOTAL_PID))
    const nextPidTabList = [TOTAL_PID, ...pids]
    pidTabList.value = nextPidTabList
    if (!nextPidTabList.includes(activePid.value)) {
      activePid.value = TOTAL_PID
    }
  } else {
    currentPath.value = ''
    activePid.value = TOTAL_PID
    pidTabList.value = []
  }
}, { immediate: true })

// ---- 事件处理 ----

/** 文件选择 */
function handleFileSelect(node: TreeNode) {
  currentPath.value = node.path || node.name
}

/** 开始拖拽调整侧边栏宽度 */
function startResize(e: MouseEvent) {
  e.preventDefault()
  e.stopPropagation()

  isResizing.value = true
  const startX = e.clientX
  const startWidth = sidebarWidth.value

  resizeMoveHandler = (moveEvent: MouseEvent) => {
    if (!isResizing.value) return
    const dist = moveEvent.clientX - startX
    sidebarWidth.value = Math.max(150, Math.min(800, startWidth + dist))
  }

  resizeUpHandler = () => {
    isResizing.value = false
    if (resizeMoveHandler) {
      document.removeEventListener('mousemove', resizeMoveHandler)
    }
    if (resizeUpHandler) {
      document.removeEventListener('mouseup', resizeUpHandler)
    }
    resizeMoveHandler = null
    resizeUpHandler = null
  }

  document.addEventListener('mousemove', resizeMoveHandler)
  document.addEventListener('mouseup', resizeUpHandler)
}

// ---- 生命周期 ----

onUnmounted(() => {
  // 清理拖拽事件监听器
  if (resizeMoveHandler) {
    document.removeEventListener('mousemove', resizeMoveHandler)
    resizeMoveHandler = null
  }
  if (resizeUpHandler) {
    document.removeEventListener('mouseup', resizeUpHandler)
    resizeUpHandler = null
  }
})
</script>

<style scoped>
/* ---- 整体容器 ----
   左右分栏,填满格子高度 */
.file-io-tree-panel {
  display: flex;
  height: 100%;
  min-height: 480px;
  background: var(--bg-color-white);
  border: 1px solid var(--border-color-light);
  overflow: hidden;
}

/* ---- 左侧侧边栏 ----
   固定宽度,可拖拽调整 */
.file-tree-sidebar {
  width: 350px;
  border-right: 1px solid var(--border-color-lighter);
  overflow: hidden;
  background: var(--bg-color);
  position: relative;
  z-index: 1;
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
}

.file-tree-title {
  padding: 15px;
  font-weight: bold;
  border-bottom: 1px solid var(--border-color-lighter);
  color: var(--text-color-regular);
  background: var(--bg-color-white);
  flex-shrink: 0;
}

.file-tree-search {
  padding: 8px 12px;
  background: var(--bg-color-white);
  border-bottom: 1px solid var(--border-color-lighter);
  flex-shrink: 0;
}

.tree-search-empty {
  padding: 24px 16px;
  text-align: center;
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
}

.file-tree-scroll {
  flex: 1;
  overflow-y: auto;
}

/* ---- 拖拽手柄 ----
   右侧边缘,鼠标悬停变色 */
.resize-handle {
  position: absolute;
  top: 0;
  right: 0;
  width: 3px;
  height: 100%;
  background-color: var(--border-color-base);
  cursor: col-resize;
  z-index: 10;
  transition: background-color 0.1s ease;
}

.resize-handle:hover {
  background-color: var(--primary-color);
}

/* ---- 右侧主区域 ----
   填充剩余空间 */
.file-tree-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}

/* ---- 空状态 ---- */
.empty-state {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  color: var(--text-color-secondary);
}

/* ---- 监控容器 ---- */
.monitor-container {
  display: flex;
  flex-direction: column;
  height: 100%;
  width: 100%;
  overflow: hidden;
}

.file-meta-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 20px;
  border-bottom: 1px solid var(--border-color-lighter);
  background: var(--bg-color-white);
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
  flex-shrink: 0;
}

.file-meta-path {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--text-color-regular);
  font-weight: 600;
}

.file-meta-item {
  white-space: nowrap;
}

.custom-tabs {
  background: var(--bg-color-white);
  padding: 10px 20px 0 20px;
  border-bottom: 1px solid var(--border-color-lighter);
  flex-shrink: 0;
}

.pid-tab-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

/* ---- 数据仪表板 ----
   flex: 1 填充,可滚动 */
.data-dashboard {
  flex: 1;
  padding: 20px;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 20px;
}

/* ---- 统计行 ---- */
.stats-row {
  display: flex;
  gap: 20px;
  flex-shrink: 0;
}

.stat-card {
  flex: 1;
  border: 1px solid var(--border-color-lighter);
  border-radius: var(--border-radius-md);
  padding: 12px 16px;
  box-shadow: var(--box-shadow-light, 0 1px 3px rgba(0, 0, 0, 0.05));
}

.stat-card-header {
  font-size: var(--font-size-sm);
  color: var(--text-color-secondary);
  margin-bottom: 8px;
}

.stat-value {
  font-size: var(--font-size-xl, 24px);
  font-weight: bold;
  text-align: center;
}

.text-green {
  color: var(--success-color, #67c23a);
}

/* ---- 图表网格 ----
   两列网格承载 3 个图位 */
.charts-grid {
  display: grid;
  grid-template-columns: repeat(2, 1fr);
  grid-template-rows: repeat(2, 1fr);
  gap: 20px;
  min-width: 0;
  width: 100%;
  box-sizing: border-box;
  flex: 1;
  min-height: 400px;
}

.chart-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  min-height: 180px;
}

.chart-cell-title {
  font-size: var(--font-size-md, 14px);
  font-weight: 600;
  color: var(--primary-color, #249eff);
  flex-shrink: 0;
}

.chart-unit {
  font-size: var(--font-size-sm, 12px);
  font-weight: 400;
  color: var(--text-color-secondary, #909399);
}

.chart-placeholder {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 180px;
  border: 1px dashed var(--border-color-lighter);
  border-radius: var(--border-radius-md);
  color: var(--text-color-secondary);
  font-size: var(--font-size-sm);
  background: var(--bg-color);
}

/* ---- 响应式 ----
   小屏: 单列布局 */
@media (max-width: 1200px) {
  .charts-grid {
    grid-template-columns: 1fr;
    grid-template-rows: repeat(3, 1fr);
  }
}

@media (max-width: 768px) {
  .stats-row,
  .file-meta-bar {
    flex-direction: column;
    align-items: stretch;
    gap: 10px;
  }

  .file-io-tree-panel {
    flex-direction: column;
  }

  .file-tree-sidebar {
    width: 100% !important;
    height: 200px;
    border-right: none;
    border-bottom: 1px solid var(--border-color-lighter);
  }
}
</style>
