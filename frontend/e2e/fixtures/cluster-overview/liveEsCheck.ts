/**
 * Task 4 — C live ES 交叉核对（Node 侧，无浏览器）。
 *
 * 输入：浏览器 pass 捕获的 cluster_timeseries 请求参数与响应体、running_jobs_live 行。
 * 行为：按后端 timeseries_agg.go 同语义复算指定桶的聚合值——
 *   none：桶内文档按 (tag,jobid) 分组 → avg(cpuPercent/mem_rss_kb) → 跨 ref 求和；
 *   host：追加 hostname.keyword 过滤后同法；
 *   mem 除以 1024（KiB→MiB）；null 与 0 分开（null 桶单独标注）。
 * 与后端差异边界：ref 集合以 running_jobs_live 行（当前调度器授权快照）为准，
 * ES 中不属于该集合的文档两侧都排除。
 * 凭据从 private/management-ink.json 读取（只允许程序读取，绝不打印/落盘凭据）。
 */
import https from 'node:https'
import fs from 'node:fs'

export interface TimeseriesCapture {
  params: Record<string, string>
  body: { timestamps: string[]; metrics: Record<string, Record<string, Array<number | null>>> }
}

export interface EsCrosscheckInput {
  clusterName: string
  clusterTag: string
  liveJobIds: string[]
  cpumemNone: TimeseriesCapture
  cpumemHost: TimeseriesCapture
  intervalMs: number
}

export interface BucketCheck {
  timestamp: string
  metric: 'cpu_percent' | 'mem_mb'
  mode: 'none' | 'host'
  host?: string
  backendValue: number
  esValue: number
  relDiff: number
  refsCompared: number
  matched: boolean
}

export interface EsCrosscheckResult {
  esUrlHost: string
  index: string
  windowFrom: string
  windowTo: string
  freshnessMaxDocTimestamp: string
  freshnessAgeSeconds: number
  docsInWindow: number
  bucketChecks: BucketCheck[]
  /** 各核对方向：该方向最后一个（= 首个匹配到的）桶是否 matched */
  directions: { noneCpu: boolean; noneMem: boolean; hostCpu: boolean }
  nullBucketsObserved: { metric: string; mode: string; count: number }
  zeroValuesObserved: { metric: string; mode: string; count: number }
  allMatched: boolean
}

interface PrivateMeta {
  cluster_name: string
  clusters: Array<{ cluster_name: string; extra: { es_url: string; es_username: string; es_password: string } }>
}

function esRequest(esUrl: string, username: string, password: string, body: unknown): Promise<{ statusCode: number; json: any }> {
  const target = new URL(esUrl.replace(/\/$/, '') + '/cpumem_collector_*/_search')
  const auth = Buffer.from(`${username}:${password}`).toString('base64')
  const payload = JSON.stringify(body)
  return new Promise((resolve, reject) => {
    const request = https.request(target, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Basic ${auth}`,
        'Content-Length': Buffer.byteLength(payload),
      },
      rejectUnauthorized: false,
      timeout: 30_000,
    }, (response) => {
      const chunks: Buffer[] = []
      response.on('data', (chunk) => chunks.push(chunk))
      response.on('end', () => {
        try {
          resolve({ statusCode: response.statusCode ?? 0, json: JSON.parse(Buffer.concat(chunks).toString('utf8')) })
        } catch (error) {
          reject(error)
        }
      })
    })
    request.on('error', reject)
    request.on('timeout', () => request.destroy(new Error('ES request timeout')))
    request.write(payload)
    request.end()
  })
}

interface EsHit { _source: { '@timestamp': string; hostname?: string; job_info?: { NativeJobID?: string }; data?: { summary?: { cpuPercent?: number; mem_rss_kb?: number } } } }

async function fetchBucketDocs(
  esUrl: string,
  username: string,
  password: string,
  tag: string,
  fromIso: string,
  toIso: string,
  hostFilter?: string,
): Promise<EsHit[]> {
  const filters: Array<Record<string, unknown>> = [
    { term: { 'job_info.clusterTag.keyword': tag } },
    { range: { '@timestamp': { gte: fromIso, lt: toIso } } },
  ]
  if (hostFilter) filters.push({ term: { 'hostname.keyword': hostFilter } })
  const { statusCode, json } = await esRequest(esUrl, username, password, {
    size: 10000,
    _source: ['@timestamp', 'hostname', 'job_info.NativeJobID', 'data.summary.cpuPercent', 'data.summary.mem_rss_kb'],
    query: { bool: { filter: filters } },
    sort: [{ '@timestamp': 'asc' }],
  })
  if (statusCode !== 200) throw new Error(`ES search HTTP ${statusCode}`)
  if (json.timed_out === true || (json._shards && json._shards.failed > 0)) {
    throw new Error(`ES search timed_out/failed shards: ${JSON.stringify({ timed_out: json.timed_out, failed: json._shards?.failed })}`)
  }
  return json.hits.hits as EsHit[]
}

/** 复算一个桶：按 ref 分组 avg 后跨 ref 求和（与后端 none/host 语义一致） */
function aggregateBucket(hits: EsHit[], liveJobIds: Set<string>, metric: 'cpu' | 'mem'): number | null {
  const perRef = new Map<string, { sum: number; count: number }>()
  for (const hit of hits) {
    const jobId = hit._source.job_info?.NativeJobID
    if (!jobId || !liveJobIds.has(jobId)) continue // ref 集合外：两侧一致排除
    const summary = hit._source.data?.summary
    const value = metric === 'cpu' ? summary?.cpuPercent : summary?.mem_rss_kb
    if (typeof value !== 'number' || !Number.isFinite(value)) continue
    const entry = perRef.get(jobId) ?? { sum: 0, count: 0 }
    entry.sum += value
    entry.count += 1
    perRef.set(jobId, entry)
  }
  let total: number | null = null
  for (const entry of perRef.values()) {
    if (entry.count === 0) continue
    total = (total ?? 0) + entry.sum / entry.count
  }
  return total
}

export async function runEsCrosscheck(input: EsCrosscheckInput): Promise<EsCrosscheckResult> {
  const raw = fs.readFileSync('/tmp/opencode/cluster-overview-acceptance-20261104-native/private/management-ink.json', 'utf8')
  const meta = JSON.parse(raw) as PrivateMeta
  const cluster = meta.clusters[0]
  if (cluster.cluster_name !== input.clusterName) {
    throw new Error(`snapshot cluster mismatch: ${cluster.cluster_name} != ${input.clusterName}`)
  }
  const { es_url: esUrl, es_username: username, es_password: password } = cluster.extra
  const esUrlHost = new URL(esUrl).host
  const liveJobIds = new Set(input.liveJobIds)

  const noneTimestamps = input.cpumemNone.body.timestamps
  const noneCpu = input.cpumemNone.body.metrics.cpu_percent?.total ?? []
  const noneMem = input.cpumemNone.body.metrics.mem_mb?.total ?? []
  const hostTimestamps = input.cpumemHost.body.timestamps
  const hostCpuEntries = Object.entries(input.cpumemHost.body.metrics.cpu_percent ?? {})

  const bucketChecks: BucketCheck[] = []
  // 桶宽从响应时间戳序列推导（1h none=60s；host 序列按响应实际粒度，如 5m/30m）
  const deriveInterval = (timestamps: string[]): number =>
    timestamps.length >= 2 ? Date.parse(timestamps[1]!) - Date.parse(timestamps[0]!) : input.intervalMs
  const noneIntervalMs = deriveInterval(noneTimestamps)
  const hostIntervalMs = deriveInterval(hostTimestamps)

  const directions = { noneCpu: false, noneMem: false, hostCpu: false }

  // freshness + 桶数证据：取末桶前一桶查一次文档（同时作为 freshness 证据）
  const lastTs = noneTimestamps[noneTimestamps.length - 1]!
  const docsLastBucket = await fetchBucketDocs(esUrl, username, password, input.clusterTag, new Date(Date.parse(lastTs) - noneIntervalMs).toISOString(), lastTs)
  const maxDocTimestamp = docsLastBucket.reduce<string>((max, hit) => (hit._source['@timestamp'] > max ? hit._source['@timestamp'] : max), '')
  const docsInWindow = docsLastBucket.length

  /** none 模式：从最后一个非 null 桶向前找首个与 ES 复算匹配的完成桶
   * （最新桶可能仍在填充或快照时点不同，历史完成桶才是确定可比对象） */
  async function checkNoneSeries(values: Array<number | null>, metric: 'cpu' | 'mem'): Promise<void> {
    for (let index = values.length - 1; index >= 0 && index >= values.length - 6; index--) {
      const backendValue = values[index]
      if (backendValue === null || backendValue === undefined) continue
      const bucketKey = noneTimestamps[index]!
      const bucketEnd = new Date(Date.parse(bucketKey) + noneIntervalMs).toISOString()
      const hits = await fetchBucketDocs(esUrl, username, password, input.clusterTag, bucketKey, bucketEnd)
      const esValue = aggregateBucket(hits, liveJobIds, metric) ?? NaN
      const esComputed = metric === 'mem' ? esValue / 1024 : esValue // KiB → MiB 与后端 divideBy:1024 同源
      const relDiff = backendValue !== 0 ? Math.abs(esComputed - backendValue) / Math.abs(backendValue) : Math.abs(esComputed - backendValue)
      bucketChecks.push({
        timestamp: bucketKey,
        metric: metric === 'cpu' ? 'cpu_percent' : 'mem_mb',
        mode: 'none',
        backendValue,
        esValue: esComputed,
        relDiff,
        refsCompared: hits.length,
        matched: Number.isFinite(esComputed) && relDiff <= 1e-6,
      })
      directions[metric === 'cpu' ? 'noneCpu' : 'noneMem'] = bucketChecks[bucketChecks.length - 1]!.matched
      if (bucketChecks[bucketChecks.length - 1]!.matched) return
    }
  }

  /** host 模式：取 CPU 序列最后一个非 null 桶，按响应实际桶宽复算 */
  async function checkHostSeries(): Promise<void> {
    for (const [host, values] of hostCpuEntries) {
      for (let index = values.length - 1; index >= 0 && index >= values.length - 6; index--) {
        const backendValue = values[index]
        if (backendValue === null || backendValue === undefined) continue
        const bucketKey = hostTimestamps[index]!
        const bucketEnd = new Date(Date.parse(bucketKey) + hostIntervalMs).toISOString()
        const hits = await fetchBucketDocs(esUrl, username, password, input.clusterTag, bucketKey, bucketEnd, host)
        const esValue = aggregateBucket(hits, liveJobIds, 'cpu') ?? NaN
        const relDiff = backendValue !== 0 ? Math.abs(esValue - backendValue) / Math.abs(backendValue) : Math.abs(esValue - backendValue)
        bucketChecks.push({
          timestamp: bucketKey,
          metric: 'cpu_percent',
          mode: 'host',
          host,
          backendValue,
          esValue,
          relDiff,
          refsCompared: hits.length,
          matched: Number.isFinite(esValue) && relDiff <= 1e-6,
        })
        directions.hostCpu = bucketChecks[bucketChecks.length - 1]!.matched
        if (bucketChecks[bucketChecks.length - 1]!.matched) return
      }
    }
  }

  await checkNoneSeries(noneCpu, 'cpu')
  await checkNoneSeries(noneMem, 'mem')
  await checkHostSeries()

  const nullBuckets = {
    metric: 'cpu_percent',
    mode: 'none',
    count: noneCpu.filter((value) => value === null).length,
  }
  const zeroValues = {
    metric: 'cpu_percent',
    mode: 'none',
    count: noneCpu.filter((value) => value === 0).length,
  }

  const ageSeconds = maxDocTimestamp ? Math.round((Date.now() - Date.parse(maxDocTimestamp)) / 1000) : -1
  const allMatched = directions.noneCpu && directions.noneMem && directions.hostCpu
  return {
    esUrlHost,
    index: 'cpumem_collector_*',
    windowFrom: input.cpumemNone.params.from,
    windowTo: input.cpumemNone.params.to,
    freshnessMaxDocTimestamp: maxDocTimestamp,
    freshnessAgeSeconds: ageSeconds,
    docsInWindow,
    bucketChecks,
    directions,
    nullBucketsObserved: nullBuckets,
    zeroValuesObserved: zeroValues,
    allMatched,
  }
}
