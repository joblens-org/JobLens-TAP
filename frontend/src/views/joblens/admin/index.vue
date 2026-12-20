<template>
  <el-config-provider :locale="zhCn">
    <div class="admin-overview">
      <header class="page-heading">
        <div>
          <p class="eyebrow">管理员视图</p>
          <h1>资源与作业总览</h1>
          <p class="subtitle">{{ activePanel === 'jobs' ? '按实验组和作业类型检索，查看采样情况并选择运行作业。' : '以注册的计算节点为范围，查看资源配置与采集状态。' }}</p>
        </div>
        <div class="header-actions">
          <span class="refresh-status">{{ !visible ? '页面隐藏，已暂停刷新' : activePanel === 'jobs' ? (jobsAutoRefresh ? '作业每 60 秒刷新' : '作业手动刷新') : '资源每 30 秒刷新' }}<br>更新于 {{ time(overview?.generated_at) }}</span>
          <el-switch v-if="activePanel === 'jobs'" v-model="jobsAutoRefresh" aria-label="自动刷新作业" active-text="自动刷新" />
          <el-button :loading="loading" @click="loadOverview">{{ activePanel === 'jobs' ? '刷新作业' : '刷新资源' }}</el-button>
          <el-button @click="openHistory">批次历史</el-button>
        </div>
      </header>

      <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
      <details v-if="warningCount" class="source-notice" role="alert">
        <summary>{{ warningCount }} 个数据源异常或不完整；作业统计仅包含已返回结果。点击查看详情</summary>
        <div class="source-notice-list">
          <p v-for="source in incompleteSources" :key="`${source.cluster_name}/${source.tag}`">{{ source.cluster_name }} / {{ source.tag }}：{{ source.error || statusLabel(source.status) }}</p>
          <p v-if="!incompleteSources.length">采样覆盖无法确认，请缩小作业查询范围。</p>
        </div>
      </details>

      <el-tabs v-model="activePanel" class="section-tabs" aria-label="管理员视图">
        <el-tab-pane name="resources" label="资源总览" lazy>
          <div v-if="activePanel === 'resources'" class="resource-panel">
            <section class="filters" aria-label="资源筛选">
              <label>集群
                <el-select v-model="filters.cluster" aria-label="集群" placeholder="全部集群" clearable>
                  <el-option label="全部集群" value="" />
                  <el-option v-for="cluster in clusters" :key="cluster.name" :label="cluster.display_name || cluster.name" :value="cluster.name" />
                </el-select>
              </label>
              <label>CPU 型号
                <el-select v-model="filters.cpuModel" aria-label="CPU 型号" placeholder="全部型号" clearable filterable>
                  <el-option label="未知型号" value="__unknown__" />
                  <el-option v-for="model in cpuModels" :key="model" :label="model" :value="model" />
                </el-select>
              </label>
              <label for="admin-memory">最低内存（GiB）
                <input id="admin-memory" v-model.number="filters.minMemoryGiB" type="number" min="0" step="1" placeholder="不限">
              </label>
              <label>GPU
                <el-select v-model="filters.gpuModel" aria-label="GPU" placeholder="全部配置" clearable filterable>
                  <el-option label="已知无 GPU" value="__none__" />
                  <el-option label="GPU 配置未知" value="__unknown__" />
                  <el-option v-for="model in gpuModels" :key="model" :label="model" :value="model" />
                </el-select>
              </label>
              <label>标签
                <el-select v-model="filters.tag" aria-label="标签" placeholder="全部标签" clearable>
                  <el-option v-for="tag in tags" :key="tag" :label="tag" :value="tag" />
                </el-select>
              </label>
              <el-button @click="resetFilters">重置筛选</el-button>
            </section>

            <div v-if="activeJobConditions.length" class="applied-job-conditions" aria-label="生效的作业条件">
              <strong>当前作业统计范围：</strong>
              <el-tag v-for="condition in activeJobConditions" :key="condition.label" size="small" type="info">{{ condition.label }} {{ condition.value }}</el-tag>
              <el-button link type="primary" @click="clearJobFilters(true)">清除作业条件</el-button>
            </div>

            <section class="summary" aria-label="当前筛选统计">
              <article><span>注册节点</span><strong data-testid="registered-nodes">{{ stats.registeredNodes }}</strong><small>已知配置 {{ stats.configKnownNodes }} · 未知 {{ stats.unknownConfigNodes }}</small></article>
              <article><span>物理核 / 线程</span><strong>{{ formatCapacity(stats.physicalCores) }} <em>/ {{ formatCapacity(stats.threads) }}</em></strong><small>已知硬件容量小计</small></article>
              <article><span>配置内存容量</span><strong>{{ formatBytes(stats.memoryBytes) }}</strong><small>系统可见内存小计：{{ formatBytes(stats.systemMemoryBytes) }}</small></article>
              <article><span>GPU 数量</span><strong>{{ formatCapacity(stats.gpuCount) }}</strong><small>未知 GPU 配置 {{ unknownGPUCount }} 个节点</small></article>
              <article><span>已返回作业</span><strong>{{ stats.jobCount }}</strong><small>当前筛选 · {{ Object.keys(stats.userCounts).length }} 位用户</small></article>
              <article><span>节点作业实例采样</span><strong>{{ stats.sampledInstances }} <em>/ {{ stats.inScopeInstances }}</em></strong><small>已采样 / 范围内实例</small></article>
            </section>
            <p class="capacity-note">硬件容量不表示整机实时利用率。内存筛选优先使用配置值，缺失时使用系统可见值。CPU、RSS 和 I/O 排名仅反映已有样本的作业；未知值不计作零。</p>

            <section class="distributions" aria-label="状态分布">
              <div><b>节点状态</b><el-tag v-for="(count, state) in stats.statusCounts" :key="state" type="info" size="small">{{ statusLabel(String(state)) }} {{ count }}</el-tag><span v-if="!filtered.nodes.length">无节点</span></div>
              <div><b>CPU 分布</b><el-tag v-for="(count, model) in stats.cpuModels" :key="model" type="info" size="small">{{ model }} {{ count }}</el-tag></div>
              <div><b>GPU 分布</b><el-tag v-for="(count, model) in stats.gpuModels" :key="model" type="info" size="small">{{ model }} {{ count }}</el-tag><span v-if="!Object.keys(stats.gpuModels).length">{{ !filtered.nodes.length ? '暂无节点' : unknownGPUCount ? '尚无已知 GPU 型号' : '已知无 GPU' }}</span></div>
              <div><b>作业状态</b><el-tag v-for="(count, state) in stats.jobStatusCounts" :key="state" type="info" size="small">{{ statusLabel(String(state)) }} {{ count }}</el-tag><span v-if="!filtered.jobs.length">无作业</span></div>
              <div><b>用户作业数</b><el-tag v-for="[owner, count] in topUsers" :key="owner" type="info" size="small">{{ owner }} {{ count }}</el-tag><span v-if="Object.keys(stats.userCounts).length > 10">只显示前 10 位用户</span></div>
            </section>

            <section class="table-panel" aria-label="注册节点">
              <div class="section-heading"><h2>注册节点 <small>{{ filtered.nodes.length }}</small></h2><el-tag v-if="filters.nodeId" closable @close="filters.nodeId = ''">节点筛选：{{ selectedNodeHostname }}</el-tag></div>
              <el-table :data="pagedNodes" data-testid="admin-node-table" row-key="id" :default-sort="{ prop: 'hostname', order: 'ascending' }" empty-text="当前筛选下没有注册节点" @sort-change="sortNodes">
                <el-table-column prop="hostname" label="节点" min-width="180" sortable="custom"><template #default="{ row }"><el-button link type="primary" @click="filters.nodeId = row.id">{{ row.hostname }}</el-button></template></el-table-column>
                <el-table-column label="集群 / 标签" min-width="160"><template #default="{ row }"><div>{{ row.cluster_names.join('、') }}</div><small class="muted">{{ row.tags.join('、') || '无标签' }}</small></template></el-table-column>
                <el-table-column prop="status" label="状态" width="110" sortable="custom"><template #default="{ row }">{{ statusLabel(row.status) }}</template></el-table-column>
                <el-table-column label="调度器状态" min-width="120"><template #default="{ row }">{{ statusLabel(row.scheduler_state) }}</template></el-table-column>
                <el-table-column label="CPU / 架构 / 物理核 / 线程" min-width="215"><template #default="{ row }"><div>{{ row.hardware.cpu_model || '未知' }}</div><small>{{ row.hardware.cpu_arch || '架构未知' }} · {{ formatCapacity(row.hardware.physical_cores) }} 核 / {{ formatCapacity(row.hardware.threads) }} 线程</small></template></el-table-column>
                <el-table-column prop="memory" label="内存容量" min-width="150" sortable="custom"><template #default="{ row }"><div>配置 {{ formatBytes(row.hardware.memory_bytes) }}</div><small class="muted">可见 {{ formatBytes(row.hardware.system_memory_bytes) }}</small></template></el-table-column>
                <el-table-column label="GPU" min-width="140"><template #default="{ row }">{{ gpuText(row) }}</template></el-table-column>
                <el-table-column label="配置来源 / 匹配" min-width="135"><template #default="{ row }"><div>{{ statusLabel(row.hardware.source) }}</div><small class="muted">{{ statusLabel(row.config_match) }}</small></template></el-table-column>
                <el-table-column prop="running_jobs" :label="classAdActive ? '匹配的运行作业' : '运行作业'" min-width="130" sortable="custom" />
                <el-table-column label="采集 / 最近样本" min-width="165"><template #default="{ row }"><div>{{ sampleStatusLabel(row.collection_status) }}</div><small class="muted">{{ time(row.last_sample_at) }}</small></template></el-table-column>
                <el-table-column label="诊断" width="80" fixed="right"><template #default="{ row }"><el-button link type="primary" @click="drawerNodeId = row.id">诊断</el-button></template></el-table-column>
              </el-table>
              <el-pagination v-model:current-page="nodePage" :page-size="20" :total="filtered.nodes.length" layout="total, prev, pager, next" />
            </section>
          </div>
        </el-tab-pane>
        <el-tab-pane name="jobs" label="作业检索" lazy>
          <div v-if="activePanel === 'jobs'" class="jobs-panel">
            <form class="classad-filters" aria-label="Condor 作业筛选" @submit.prevent="applyClassAdFilters">
              <label>集群
                <el-select v-model="filters.cluster" aria-label="集群" :title="selectedClusterTitle" placeholder="全部集群（建议先选择）" filterable clearable>
                  <el-option label="全部集群" value="" />
                  <el-option v-for="cluster in clusters" :key="cluster.name" :label="cluster.display_name || cluster.name" :value="cluster.name" />
                </el-select>
              </label>
              <label>实验组 <small>HepJob_RealGroup</small>
                <el-input v-model="classAdDraft.hepRealGroup" aria-label="HepJob_RealGroup" placeholder="例如 juno，留空不限" maxlength="256" clearable />
              </label>
              <label>作业类型 <small>HepJob_JobType</small>
                <el-input v-model="classAdDraft.hepJobType" aria-label="HepJob_JobType" placeholder="输入完整类型，留空不限" maxlength="256" clearable />
              </label>
              <el-button native-type="submit" type="primary">查询作业</el-button>
              <el-button @click="clearJobFilters(false)">清空作业条件</el-button>
              <p class="classad-note">实验组和作业类型在 Condor 调度器中精确查询；未填写时可能返回大量作业。下方条件只筛选已返回的结果。</p>
            </form>
            <p v-if="classAdActive" class="active-query" data-testid="classad-scope">当前查询：<el-tag v-if="filters.hepRealGroup" size="small">实验组 {{ filters.hepRealGroup }}</el-tag><el-tag v-if="filters.hepJobType" size="small">作业类型 {{ filters.hepJobType }}</el-tag><span>节点运行作业数和采样排名也按此条件统计。</span></p>
            <p v-if="resourceRestrictions" class="resource-restrictions">作业还受节点规格或已选节点的范围限制。<el-button link type="primary" @click="clearResourceRestrictions">清除节点条件</el-button></p>

            <section class="table-panel" aria-label="作业列表">
              <div class="section-heading job-heading"><h2>作业结果 <small>{{ loading ? '查询中…' : `显示 ${filtered.jobs.length} / 已返回 ${overview?.jobs.length ?? 0} 条` }}</small></h2><div class="batch-actions"><span class="muted">已选 {{ selectedJobs.length }} / 50</span><el-button type="primary" :disabled="!selectedJobs.length" @click="previewBatch">预览批量采集</el-button></div></div>
              <div class="job-filters">
                <span class="muted">在已返回作业中筛选</span>
                <el-input v-model="filters.search" aria-label="搜索作业或用户" placeholder="搜索作业 ID / 用户" clearable />
                <el-select v-model="filters.jobStatus" aria-label="作业状态" placeholder="全部作业状态" clearable><el-option v-for="state in jobStatuses" :key="state" :value="state" :label="statusLabel(state)" /></el-select>
                <el-input v-model="filters.owner" aria-label="作业用户" placeholder="用户（精确）" clearable />
                <el-select v-model="filters.tag" aria-label="调度器标签" placeholder="全部调度器标签" clearable filterable><el-option v-for="tag in tags" :key="tag" :value="tag" :label="tag" /></el-select>
                <span class="muted">{{ filters.cluster ? '仅可选择当前集群可采集的运行中作业。' : '批量采集前请选择一个集群。' }}</span>
              </div>
              <el-table :data="pagedJobs" data-testid="admin-job-table" row-key="key" :empty-text="loading ? '正在查询作业…' : '当前条件下暂无已返回作业'" @sort-change="sortJobs">
                <el-table-column type="expand"><template #default="{ row }">
                  <p class="job-detail-line">集群 {{ row.cluster_name }} · 调度器标签 {{ row.tag }} · 提交时间 {{ time(row.submitted_at) }}</p>
                  <div class="job-nodes"><h4>各节点采集状态</h4><div v-for="node in row.node_refs" :key="node.hostname" class="job-node">
                    <b>{{ node.hostname }}</b><el-tag size="small" type="info">{{ node.in_scope ? '注册范围内' : '范围外，已跳过' }}</el-tag>
                    <span v-if="!Object.keys(node.collectors).length" class="muted">暂无采集器状态</span>
                    <div v-for="(collector, name) in node.collectors" :key="name" class="collector-line">{{ name }} · {{ statusLabel(collector.registration === 'missing' ? 'unregistered' : collector.registration) }} · {{ sampleStatusLabel(collector.sample_status) }} · 最近样本 {{ time(collector.latest_at) }} · 周期 {{ formatCapacity(collector.period_ms) }} 毫秒</div>
                    <div v-for="step in node.steps" :key="step.step_id" class="step-evidence"><b>步骤 {{ step.step_id }}</b><div v-for="(collector, name) in step.collectors" :key="name" class="collector-line">{{ name }} · {{ statusLabel(collector.registration === 'missing' ? 'unregistered' : collector.registration) }} · {{ sampleStatusLabel(collector.sample_status) }} · 最近样本 {{ time(collector.latest_at) }}</div></div>
                  </div></div>
                </template></el-table-column>
                <el-table-column width="48">
                  <template #header><input type="checkbox" aria-label="选择当前页作业" :disabled="!filters.cluster" :checked="allPageSelected" @change="togglePage(($event.target as HTMLInputElement).checked)"></template>
                  <template #default="{ row }"><input type="checkbox" :aria-label="`选择作业 ${row.job_id}`" :checked="selectedKeys.includes(row.key)" :disabled="!canSelect(row)" @change="toggleJob(row, ($event.target as HTMLInputElement).checked)"></template>
                </el-table-column>
                <el-table-column prop="job_id" label="作业 ID" min-width="125" sortable="custom" />
                <el-table-column prop="owner" label="用户" min-width="85" sortable="custom" />
                <el-table-column prop="status" label="状态" min-width="90" sortable="custom"><template #default="{ row }">{{ statusLabel(row.status) }}</template></el-table-column>
                <el-table-column prop="hepjob_real_group" label="实验组 / 类型" min-width="165" sortable="custom"><template #default="{ row }"><div>{{ row.hepjob_real_group || '未提供' }}</div><small class="muted">{{ row.hepjob_job_type || '类型未知' }}</small></template></el-table-column>
                <el-table-column label="节点" min-width="155"><template #default="{ row }"><div>{{ primaryHost(row) }}</div><small v-if="row.node_refs.length > 1" class="muted">另 {{ row.node_refs.length - 1 }} 个节点 · </small><small v-if="hasOutOfScope(row)" class="muted">含范围外节点</small></template></el-table-column>
                <el-table-column label="已采样资源" min-width="205"><template #default="{ row }"><div>CPU {{ formatCapacity(row.metrics.cpu_cores) }}{{ row.metrics.cpu_cores == null ? '' : ' 核' }}</div><small class="muted">RSS {{ formatBytes(row.metrics.rss_bytes) }} · I/O {{ formatBytes(row.metrics.io_bytes_per_second) }}{{ row.metrics.io_bytes_per_second == null ? '' : '/s' }}</small></template></el-table-column>
                <el-table-column label="查看" min-width="90" fixed="right"><template #default="{ row }"><router-link :to="observationRoute(row)">只读查看</router-link></template></el-table-column>
              </el-table>
              <el-pagination v-model:current-page="jobPage" :page-size="20" :total="filtered.jobs.length" layout="total, prev, pager, next" />
            </section>
            <details class="ranking-details" @toggle="onRankingToggle">
              <summary>查看当前结果的 CPU、RSS 和 I/O 排名</summary>
              <Rankings v-if="rankingOpen" :jobs="filtered.jobs" />
            </details>
          </div>
        </el-tab-pane>
      </el-tabs>
      <NodeDrawer :node-id="drawerNodeId" :job-filters="classAdQuery" @close="drawerNodeId = ''" />
      <BatchDrawer :open="batchOpen" :request="batchRequest" @close="batchOpen = false" @submission-started="batchCommitted = true" @submitted="loadOverview" />
    </div>
  </el-config-provider>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import { getAdminOverview, type AdminJob, type AdminNode, type AdminOverview, type BatchRequest } from '@/api/admin'
import { filterOverview, formatBytes, formatCapacity, gpuCount, nodeMemory, observationRoute, sampleStatusLabel, selectBatchJobs, statusLabel, summarizeOverview, type OverviewFilters } from '@/domain/adminOverview'
import BatchDrawer from './BatchDrawer.vue'
import NodeDrawer from './NodeDrawer.vue'
import Rankings from './Rankings.vue'

const route = useRoute()
const router = useRouter()
function queryValue(key: string): string { return typeof route.query[key] === 'string' ? route.query[key].trim() : '' }
function panelForRoute(): 'resources' | 'jobs' {
  if (route.query.view === 'resources') return 'resources'
  return route.query.view === 'jobs' || queryValue('hepjob_job_type') || queryValue('hepjob_real_group') ? 'jobs' : 'resources'
}
const overview = ref<AdminOverview | null>(null)
const clusters = ref<AdminOverview['clusters']>([])
const loading = ref(false)
const error = ref('')
const visible = ref(document.visibilityState === 'visible')
const activePanel = ref<'resources' | 'jobs'>(panelForRoute())
const jobsAutoRefresh = ref(false)
const rankingOpen = ref(false)
const filters = reactive<OverviewFilters>({ cluster: queryValue('cluster_name'), cpuModel: '', minMemoryGiB: undefined, gpuModel: '', tag: '', nodeId: '', jobStatus: '', owner: '', search: '', hepJobType: queryValue('hepjob_job_type'), hepRealGroup: queryValue('hepjob_real_group') })
const classAdDraft = reactive({ hepJobType: filters.hepJobType || '', hepRealGroup: filters.hepRealGroup || '' })
const classAdActive = computed(() => Boolean(filters.hepJobType || filters.hepRealGroup))
const classAdQuery = computed(() => ({ hepjob_job_type: filters.hepJobType || undefined, hepjob_real_group: filters.hepRealGroup || undefined }))
const activeJobConditions = computed(() => [
  { label: '实验组', value: filters.hepRealGroup },
  { label: '作业类型', value: filters.hepJobType },
  { label: '作业状态', value: filters.jobStatus ? statusLabel(filters.jobStatus) : '' },
  { label: '用户', value: filters.owner },
  { label: '关键词', value: filters.search },
].filter(condition => condition.value))
const filtered = computed(() => filterOverview(overview.value?.nodes ?? [], overview.value?.jobs ?? [], filters))
const stats = computed(() => summarizeOverview(filtered.value.nodes, filtered.value.jobs))
const unknownGPUCount = computed(() => filtered.value.nodes.filter(node => gpuCount(node) == null).length)
const incompleteSources = computed(() => (overview.value?.sources ?? []).filter(source => !source.complete || source.error))
const warningCount = computed(() => Math.max(incompleteSources.value.length, overview.value && !overview.value.summary.coverage_complete ? 1 : 0))
const topUsers = computed(() => Object.entries(stats.value.userCounts).sort((a, b) => b[1] - a[1]).slice(0, 10))
const resourceRestrictions = computed(() => Boolean(filters.cpuModel || filters.minMemoryGiB || filters.gpuModel || filters.nodeId))
const cpuModels = computed(() => [...new Set(overview.value?.nodes.map(node => node.hardware.cpu_model).filter(Boolean) ?? [])].sort())
const gpuModels = computed(() => [...new Set(overview.value?.nodes.flatMap(node => node.hardware.gpus?.map(gpu => gpu.model).filter(Boolean) ?? []) ?? [])].sort())
const tags = computed(() => [...new Set([...(overview.value?.nodes.flatMap(node => node.tags) ?? []), ...(overview.value?.jobs.map(job => job.tag) ?? [])])].sort())
const jobStatuses = computed(() => [...new Set(overview.value?.jobs.map(job => job.status) ?? [])].sort())
const selectedClusterTitle = computed(() => clusters.value.find(cluster => cluster.name === filters.cluster)?.display_name || filters.cluster || '全部集群')
const selectedNodeHostname = computed(() => overview.value?.nodes.find(node => node.id === filters.nodeId)?.hostname ?? filters.nodeId)
const drawerNodeId = ref('')
const selectedKeys = ref<string[]>([])
const selectedJobs = computed(() => selectBatchJobs(filtered.value.jobs, selectedKeys.value, filters.cluster ?? ''))
const batchOpen = ref(false)
const batchRequest = ref<BatchRequest | null>(null)
const batchCommitted = ref(false)
const nodePage = ref(1)
const jobPage = ref(1)
const nodeSort = ref({ prop: 'hostname', order: 'ascending' })
const jobSort = ref({ prop: 'job_id', order: 'ascending' })
function compareValues(a: unknown, b: unknown, direction: string): number {
  if (a == null) return b == null ? 0 : 1
  if (b == null) return -1
  const result = typeof a === 'number' && typeof b === 'number' ? a - b : String(a).localeCompare(String(b), 'zh-CN', { numeric: true })
  return direction === 'descending' ? -result : result
}
const pagedNodes = computed(() => [...filtered.value.nodes].sort((a, b) => {
  const prop = nodeSort.value.prop as keyof AdminNode
  return compareValues(nodeSort.value.prop === 'memory' ? nodeMemory(a) : a[prop], nodeSort.value.prop === 'memory' ? nodeMemory(b) : b[prop], nodeSort.value.order)
}).slice((nodePage.value - 1) * 20, nodePage.value * 20))
const pagedJobs = computed(() => [...filtered.value.jobs].sort((a, b) => {
  const prop = jobSort.value.prop
  return compareValues(prop in a.metrics ? a.metrics[prop as keyof AdminJob['metrics']] : a[prop as keyof AdminJob], prop in b.metrics ? b.metrics[prop as keyof AdminJob['metrics']] : b[prop as keyof AdminJob], jobSort.value.order)
}).slice((jobPage.value - 1) * 20, jobPage.value * 20))
function sortNodes(sort: { prop: string, order: string | null }) { nodeSort.value = { prop: sort.prop || 'hostname', order: sort.order || 'ascending' } }
function sortJobs(sort: { prop: string, order: string | null }) { jobSort.value = { prop: sort.prop || 'job_id', order: sort.order || 'ascending' } }
function canSelect(job: AdminJob): boolean {
  return Boolean(filters.cluster && job.cluster_name === filters.cluster && job.status === 'RUNNING' && job.batch_eligible && (selectedKeys.value.includes(job.key) || selectedJobs.value.length < 50))
}
function toggleJob(job: AdminJob, checked: boolean) {
  selectedKeys.value = selectBatchJobs(filtered.value.jobs, checked ? [...selectedKeys.value, job.key] : selectedKeys.value.filter(key => key !== job.key), filters.cluster ?? '').map(job => job.key)
}
const pageEligible = computed(() => pagedJobs.value.filter(job => job.status === 'RUNNING' && job.batch_eligible && job.cluster_name === filters.cluster))
const allPageSelected = computed(() => pageEligible.value.length > 0 && pageEligible.value.every(job => selectedKeys.value.includes(job.key)))
function togglePage(checked: boolean) {
  const keys = pageEligible.value.map(job => job.key)
  selectedKeys.value = selectBatchJobs(filtered.value.jobs, checked ? [...selectedKeys.value, ...keys] : selectedKeys.value.filter(key => !keys.includes(key)), filters.cluster ?? '').map(job => job.key)
}
function previewBatch() {
  if (!filters.cluster || !selectedJobs.value.length) return
  batchRequest.value = { cluster_name: filters.cluster, jobs: selectedJobs.value.map(job => ({ tag: job.tag, job_id: job.job_id, submitted_at: job.submitted_at })) }
  batchCommitted.value = false
  batchOpen.value = true
}
function openHistory() {
  batchRequest.value = null
  batchOpen.value = true
}
function resetFilters() {
  Object.assign(classAdDraft, { hepJobType: '', hepRealGroup: '' })
  Object.assign(filters, { cpuModel: '', minMemoryGiB: undefined, gpuModel: '', tag: '', nodeId: '', jobStatus: '', owner: '', search: '', hepJobType: '', hepRealGroup: '' })
}
function clearResourceRestrictions() {
  Object.assign(filters, { cpuModel: '', minMemoryGiB: undefined, gpuModel: '', nodeId: '' })
}
function clearJobFilters(keepTag: boolean) {
  Object.assign(classAdDraft, { hepJobType: '', hepRealGroup: '' })
  Object.assign(filters, { hepJobType: '', hepRealGroup: '', ...(keepTag ? {} : { tag: '' }), jobStatus: '', owner: '', search: '' })
}
function onRankingToggle(event: Event) {
  rankingOpen.value = (event.target as HTMLDetailsElement).open
}
function applyClassAdFilters() {
  const next = { hepJobType: classAdDraft.hepJobType.trim(), hepRealGroup: classAdDraft.hepRealGroup.trim() }
  Object.assign(classAdDraft, next)
  if (next.hepJobType === filters.hepJobType && next.hepRealGroup === filters.hepRealGroup) {
    void loadOverview()
  } else {
    Object.assign(filters, next)
  }
}
watch(filtered, () => {
  if (batchOpen.value && batchRequest.value && !batchCommitted.value && batchRequest.value.jobs.some(requested => !selectedJobs.value.some(job => job.job_id === requested.job_id && job.tag === requested.tag && job.submitted_at === requested.submitted_at))) {
    batchOpen.value = false
    error.value = '所选作业已发生变化，未提交的采集预览已撤销，请重新选择。'
  }
  selectedKeys.value = selectedJobs.value.map(job => job.key)
  nodePage.value = Math.min(nodePage.value, Math.max(1, Math.ceil(filtered.value.nodes.length / 20)))
  jobPage.value = Math.min(jobPage.value, Math.max(1, Math.ceil(filtered.value.jobs.length / 20)))
})
watch(filters, () => {
  nodePage.value = 1
  jobPage.value = 1
  batchOpen.value = false
}, { deep: true })

let generation = 0
let controller: AbortController | undefined
let timer: ReturnType<typeof setTimeout> | undefined
function scheduleRefresh() {
  if (timer) clearTimeout(timer)
  timer = undefined
  if (!visible.value) return
  const delay = activePanel.value === 'resources' ? 30_000 : jobsAutoRefresh.value ? 60_000 : 0
  if (!delay) return
  timer = setTimeout(() => {
    timer = undefined
    if (loading.value) scheduleRefresh()
    else void loadOverview()
  }, delay)
}
async function loadOverview() {
  if (!visible.value) return
  const current = ++generation
  controller?.abort()
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true
  error.value = ''
  try {
    const result = await getAdminOverview({ cluster_name: filters.cluster || undefined, ...classAdQuery.value }, signal)
    if (current !== generation) return
    overview.value = result
    clusters.value = [...new Map([...clusters.value, ...result.clusters].map(cluster => [cluster.name, cluster])).values()]
  } catch (reason) {
    if (current === generation && !signal.aborted) error.value = reason instanceof Error ? `总览加载失败：${reason.message}` : '总览加载失败，请重试'
  } finally {
    if (current === generation) {
      loading.value = false
      scheduleRefresh()
    }
  }
}
watch(() => [route.query.cluster_name, route.query.hepjob_job_type, route.query.hepjob_real_group, route.query.view], () => {
  if (route.name !== 'AdminOverview') return
  activePanel.value = panelForRoute()
  const next = { cluster: queryValue('cluster_name'), hepJobType: queryValue('hepjob_job_type'), hepRealGroup: queryValue('hepjob_real_group') }
  if (next.cluster === filters.cluster && next.hepJobType === filters.hepJobType && next.hepRealGroup === filters.hepRealGroup) return
  Object.assign(filters, next)
  Object.assign(classAdDraft, { hepJobType: next.hepJobType, hepRealGroup: next.hepRealGroup })
})
watch(activePanel, panel => {
  if (panel === 'resources') rankingOpen.value = false
  scheduleRefresh()
  void router.replace({ query: { ...route.query, view: panel } })
})
watch(jobsAutoRefresh, scheduleRefresh)
watch(() => [filters.cluster, filters.hepJobType, filters.hepRealGroup], () => {
  selectedKeys.value = []
  filters.nodeId = ''
  drawerNodeId.value = ''
  overview.value = null
  void router.replace({ query: { ...route.query, cluster_name: filters.cluster || undefined, ...classAdQuery.value } })
  void loadOverview()
})
function visibilityChanged() {
  visible.value = document.visibilityState === 'visible'
  if (visible.value && (activePanel.value === 'resources' || jobsAutoRefresh.value)) void loadOverview()
  else if (!visible.value) {
    generation++
    controller?.abort()
    loading.value = false
  }
  scheduleRefresh()
}
onMounted(() => {
  void loadOverview()
  document.addEventListener('visibilitychange', visibilityChanged)
  scheduleRefresh()
})
onUnmounted(() => {
  generation++
  controller?.abort()
  if (timer) clearTimeout(timer)
  document.removeEventListener('visibilitychange', visibilityChanged)
})
function time(value: string | null | undefined): string { return value ? new Date(value).toLocaleString('zh-CN') : '未知' }
function gpuText(node: AdminNode): string {
  if (node.hardware.gpus == null) return '未知'
  return node.hardware.gpus.map(gpu => `${gpu.model || '未知型号'} × ${gpu.count}`).join('、') || '无 GPU（0）'
}
function primaryHost(job: AdminJob): string {
  return job.node_refs.find(ref => ref.in_scope)?.hostname || job.nodes[0] || '待分配'
}
function hasOutOfScope(job: AdminJob): boolean {
  return job.node_refs.some(ref => !ref.in_scope)
}
</script>

<style scoped>
.admin-overview { padding: 28px; max-width: 1900px; margin: 0 auto; color: var(--el-text-color-primary); }
.page-heading, .section-heading, .header-actions, .batch-actions { display: flex; align-items: center; justify-content: space-between; gap: 16px; }
.page-heading { margin-bottom: 24px; align-items: flex-start; }
.eyebrow { color: var(--el-color-primary); font-size: 12px; font-weight: 600; margin: 0 0 7px; }
h1 { margin: 0; font-size: 27px; letter-spacing: -0.5px; }
.subtitle, .refresh-status, .muted, .capacity-note { color: var(--el-text-color-secondary); }
.subtitle { margin: 9px 0 0; font-size: 13px; }
.refresh-status { font-size: 12px; line-height: 1.8; text-align: right; white-space: nowrap; }
.el-alert { margin-bottom: 16px; }
.section-tabs { margin-bottom: 10px; }
.source-notice { border: 1px solid var(--el-color-warning-light-5); border-radius: 8px; background: var(--el-color-warning-light-9); margin-bottom: 14px; color: var(--el-text-color-regular); font-size: 13px; }
.source-notice summary { cursor: pointer; padding: 11px 16px; }
.source-notice-list { border-top: 1px solid var(--el-color-warning-light-5); max-height: 220px; overflow: auto; padding: 0 16px; overflow-wrap: anywhere; }
.ranking-details { margin: 22px 0; }
.ranking-details summary { color: var(--el-color-primary); cursor: pointer; margin-bottom: 12px; }
.filters { display: grid; grid-template-columns: repeat(5, minmax(130px, 1fr)) auto; align-items: end; gap: 14px; background: white; padding: 18px; border: 1px solid var(--el-border-color-lighter); border-radius: 10px; margin-bottom: 18px; }
.filters label { font-size: 12px; display: flex; flex-direction: column; gap: 8px; color: var(--el-text-color-regular); }
.filters input[type=number] { width: 100%; box-sizing: border-box; border: 1px solid var(--el-border-color); border-radius: 4px; height: 32px; padding: 0 11px; color: var(--el-text-color-regular); }
.filters input:focus { outline: 1px solid var(--el-color-primary); }
.classad-filters { display: grid; grid-template-columns: minmax(220px, 1.35fr) repeat(2, minmax(170px, 1fr)) auto auto; align-items: end; gap: 12px 16px; margin-bottom: 12px; padding: 16px 18px; background: white; border: 1px solid var(--el-border-color-lighter); border-radius: 10px; }
.classad-filters label { font-size: 12px; display: flex; flex-direction: column; gap: 7px; min-width: 0; color: var(--el-text-color-regular); }
.classad-filters label small { color: var(--el-text-color-secondary); font-weight: 400; }
.classad-filters .el-select, .classad-filters .el-input { width: 100%; }
.classad-note { grid-column: 1 / -1; margin: 0; font-size: 12px; color: var(--el-text-color-secondary); }
.active-query, .resource-restrictions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 12px; margin: 9px 0; color: var(--el-text-color-secondary); }
.applied-job-conditions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin: 0 0 16px; padding: 10px 14px; border-radius: 8px; background: var(--el-fill-color-light); font-size: 12px; }
.resource-restrictions { color: var(--el-color-warning-dark-2); }
.summary { display: grid; grid-template-columns: repeat(6, minmax(0, 1fr)); gap: 12px; }
.summary article { background: white; border: 1px solid var(--el-border-color-lighter); border-top: 3px solid var(--el-color-primary-light-5); border-radius: 8px; padding: 16px; display: flex; flex-direction: column; gap: 9px; }
.summary span { font-size: 12px; color: var(--el-text-color-secondary); }
.summary strong { font-size: clamp(20px, 1.7vw, 30px); font-variant-numeric: tabular-nums; white-space: nowrap; }
.summary em { font-size: 16px; font-style: normal; font-weight: 400; color: var(--el-text-color-secondary); }
.summary small { font-size: 11px; color: var(--el-text-color-secondary); line-height: 1.5; }
.capacity-note { font-size: 12px; margin: 12px 0 18px; }
.distributions { padding: 13px 18px; background: var(--el-fill-color-light); border-radius: 8px; display: grid; gap: 10px; margin-bottom: 18px; }
.distributions > div { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; font-size: 12px; }
.distributions b { min-width: 72px; font-weight: 500; }
.table-panel { border: 1px solid var(--el-border-color-lighter); background: white; border-radius: 10px; padding: 18px; margin: 18px 0; }
.section-heading { margin-bottom: 16px; }
h2 { font-size: 17px; margin: 0; }
h2 small { font-weight: 400; margin-left: 6px; color: var(--el-text-color-secondary); }
.el-pagination { margin-top: 16px; justify-content: flex-end; }
.job-heading { position: sticky; top: 56px; z-index: 5; padding: 8px 0; background: white; }
.job-filters { display: flex; gap: 10px; align-items: center; flex-wrap: wrap; margin: 12px 0 18px; }
.job-filters .el-input { width: 175px; }
.job-filters .el-select { width: 160px; }
.job-filters .muted, .batch-actions .muted { font-size: 12px; }
.job-nodes { margin: 12px 36px; }
.job-nodes h4 { margin: 0 0 12px; }
.job-node { padding: 10px; background: var(--el-fill-color-light); margin-bottom: 8px; }
.job-node b, .job-node .el-tag { margin-right: 10px; }
.collector-line { padding-top: 7px; font-size: 12px; }
.step-evidence { margin-top: 12px; padding-left: 12px; border-left: 2px solid var(--el-border-color); }
input[type=checkbox] { width: 16px; height: 16px; accent-color: var(--el-color-primary); cursor: pointer; }
input:disabled { cursor: not-allowed; }
a { color: var(--el-color-primary); text-decoration: none; }
@media (max-width: 1350px) { .summary { grid-template-columns: repeat(3, 1fr); } .filters { grid-template-columns: repeat(3, 1fr); } }
@media (max-width: 1100px) { .classad-filters { grid-template-columns: repeat(3, minmax(0, 1fr)); } }
@media (max-width: 900px) { .admin-overview { padding: 16px; } .page-heading { flex-direction: column; } .header-actions { flex-wrap: wrap; } .refresh-status { text-align: left; } .section-heading { align-items: flex-start; flex-wrap: wrap; } }
@media (max-width: 600px) { .summary { grid-template-columns: repeat(2, 1fr); } .filters, .classad-filters { grid-template-columns: 1fr; } .classad-note { grid-column: 1; } .job-heading { top: 52px; } }
</style>
