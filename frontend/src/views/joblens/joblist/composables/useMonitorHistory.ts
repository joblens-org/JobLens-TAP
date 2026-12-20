/**
 * useMonitorHistory - 作业监控历史记录（列表 + 客户端筛选/分页）。
 *
 * 纯前端子域：拉取用户监控历史，按搜索词客户端筛选，客户端分页。
 * 依赖外部 targetUsername（admin 代查）与 fullscreenLoading（共享加载态）。
 */
import { ref, computed, watch, type Ref } from 'vue'
import { getUserMonitorRecords } from '@/api/joblens'
import type { UserMonitorRecord, UserMonitorRecordQuery } from '@/api/joblens'
import { showError } from '@/utils/errors'

interface Options {
  targetUsername: Ref<string>
  fullscreenLoading: Ref<boolean>
}

export function useMonitorHistory({ targetUsername, fullscreenLoading }: Options) {
  const historyData = ref<UserMonitorRecord[]>([])
  const historyCurrentPage = ref(1)
  const historyPageSize = ref(10)
  const historySearchText = ref('')
  const historyArchived = ref(false)
  const historyLoadError = ref(false)

  const filteredHistoryData = computed(() => {
    const search = historySearchText.value.trim().toLowerCase()
    const visible = historyData.value.filter(row => Boolean(row.archived) === historyArchived.value)
    if (!search) return visible
    return visible.filter(row => {
      return (
        (row.jobId && String(row.jobId).toLowerCase().includes(search)) ||
        (row.cluster_name && String(row.cluster_name).toLowerCase().includes(search)) ||
        (row.owner && String(row.owner).toLowerCase().includes(search)) ||
        (row.nodeIp && String(row.nodeIp).toLowerCase().includes(search)) ||
        (row.startTime && String(row.startTime).toLowerCase().includes(search)) ||
        (row.monitorStartTime && String(row.monitorStartTime).toLowerCase().includes(search)) ||
        (row.note && String(row.note).toLowerCase().includes(search))
      )
    })
  })

  const paginatedHistoryData = computed(() => {
    const start = (historyCurrentPage.value - 1) * historyPageSize.value
    const end = start + historyPageSize.value
    return filteredHistoryData.value.slice(start, end)
  })

  const filteredHistoryTotal = computed(() => filteredHistoryData.value.length)

  // 搜索词变化重置到第一页
  watch([historySearchText, historyArchived], () => {
    historyCurrentPage.value = 1
  })

  async function getUserJobHistory(silent = false) {
    if (!silent) {
      fullscreenLoading.value = true
    }
    try {
      const query: UserMonitorRecordQuery = {
        tgt_username: targetUsername.value,
      }
      const res = await getUserMonitorRecords(query)
      if (!silent) {
        fullscreenLoading.value = false
      }
      historyLoadError.value = false
      historyData.value = res || []
    } catch (error: any) {
      if (!silent) {
        fullscreenLoading.value = false
      }
      historyLoadError.value = true
      showError(error, 'Failed to fetch monitoring history')
    }
  }

  function handleHistoryRetry() {
    getUserJobHistory()
  }

  function handleHistorySizeChange(val: number) {
    historyPageSize.value = val
    historyCurrentPage.value = 1
  }

  function handleHistoryCurrentChange(val: number) {
    historyCurrentPage.value = val
  }

  return {
    historyData,
    historyCurrentPage,
    historyPageSize,
    historySearchText,
    historyArchived,
    historyLoadError,
    filteredHistoryData,
    paginatedHistoryData,
    filteredHistoryTotal,
    getUserJobHistory,
    handleHistoryRetry,
    handleHistorySizeChange,
    handleHistoryCurrentChange,
  }
}
