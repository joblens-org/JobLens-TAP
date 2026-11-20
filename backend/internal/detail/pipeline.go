package detail

import (
	"sort"
	"strings"

	"github.com/joblens/tap/internal/collectors"
)

// 表示形态（对齐 stream_detail.Representation）。
const (
	RepresentationRaw    = "raw"
	RepresentationBucket = "bucket"
)

// raw 路径的 gauge 叶子（None = 匿名单值，如 cpu/mem）。
// job_gpu 的标量放在 summary 下（见 gaugeSource），与 cpu/net 一样按桶保留 min/max，
// 前端据此画包络带；gpu_count/total_gpu_mem_bytes 是静态量、devices 是明细快照，
// 仍走稀疏树。
var gaugeLeaves = map[string][]string{
	"job_cpu":    nil,
	"job_mem":    nil,
	"job_net":    {"send_rate", "recv_rate"},
	"job_io":     {"read_speed", "write_speed", "read_iops", "write_iops"},
	"job_fsmeta": {"ops_rate"},
	"job_gpu": {
		"avg_gpu_util", "avg_sm_util", "avg_mem_bw_util", "avg_gpu_mem_bw_util",
		"total_mem_used_bytes",
	},
}

var hasGaugeLeaves = map[string]bool{
	"job_cpu": true, "job_mem": true, "job_net": true, "job_io": true, "job_fsmeta": true,
	"job_gpu": true,
}

// bucket 路径的每 output 指标表（对齐 _SCALAR_METRICS/_COUNTER_METRICS/_HISTOGRAM_METRICS/_DETAIL_METRICS）。
var (
	scalarMetrics = map[string][]string{
		"job_cpu":    {"job_cpu"},
		"job_mem":    {"job_mem"},
		"job_net":    {"send_rate", "recv_rate"},
		"job_io":     {"read_speed", "write_speed", "read_iops", "write_iops"},
		"job_fsmeta": {"ops_rate"},
	}
	counterMetrics = map[string][]string{
		"job_io":     {"read_bytes_total", "write_bytes_total"},
		"job_fsmeta": {"ops_total"},
	}
	histogramMetrics = map[string][]string{
		"job_io_latency": {"read_hist", "write_hist"},
	}
	detailMetrics = map[string][]string{
		"job_io":     {"fileIO", "fileMeta", "processes", "paths"},
		"job_fsmeta": {"ops", "processes"},
	}
	gpuScalars = []string{
		"gpu_count", "total_gpu_mem_bytes", "avg_gpu_util", "avg_sm_util",
		"avg_mem_bw_util", "avg_gpu_mem_bw_util", "total_mem_used_bytes",
	}
)

func collectorFor(output string) string {
	for _, id := range collectors.PluginOrder {
		def, ok := collectors.Registry[id]
		if !ok {
			continue
		}
		for _, o := range def.Outputs {
			if o.Key == output {
				return id
			}
		}
	}
	return ""
}

// specsFor 每 output 的桶指标全集（顺序对齐 _specs_for）。
func specsFor(outputs map[string]string) []MetricSpec {
	var specs []MetricSpec
	for _, output := range sortedKeysStrMap(outputs) {
		for _, name := range scalarMetrics[output] {
			specs = append(specs, MetricSpec{Name: name, Kind: KindScalar})
		}
		for _, name := range counterMetrics[output] {
			specs = append(specs, MetricSpec{Name: name, Kind: KindCounter})
		}
		for _, name := range histogramMetrics[output] {
			specs = append(specs, MetricSpec{Name: name, Kind: KindHistogram})
		}
		for _, name := range detailMetrics[output] {
			specs = append(specs, MetricSpec{Name: name, Kind: KindDetail})
		}
		if output == "job_gpu" {
			for _, name := range gpuScalars {
				specs = append(specs, MetricSpec{Name: name, Kind: KindScalar})
			}
			specs = append(specs, MetricSpec{Name: "devices", Kind: KindDetail})
		}
		if output == "job_fsmeta" {
			specs = append(specs, MetricSpec{Name: "latency_hist", Kind: KindHistogram})
		}
	}
	return specs
}

// bucketMetricOrder 组帧时每 output 的指标顺序（与 specsFor 的指标全集一致）。
func bucketMetricOrder(outputs map[string]string, order []string) map[string][]string {
	table := map[string][]string{}
	for _, output := range order {
		var names []string
		names = append(names, scalarMetrics[output]...)
		names = append(names, counterMetrics[output]...)
		names = append(names, histogramMetrics[output]...)
		names = append(names, detailMetrics[output]...)
		if output == "job_gpu" {
			names = append(names, gpuScalars...)
			names = append(names, "devices")
		}
		if output == "job_fsmeta" {
			names = append(names, "latency_hist")
		}
		table[output] = names
	}
	return table
}

// PipelineConfig 管线运行参数（对齐 StreamSettings 的消费子集）。
type PipelineConfig struct {
	MaxPoints        *int
	Since            string
	Cluster          string
	ChartBufferBytes int
	Entities         int
	StatePaths       int
	StateCells       int
	StateBytes       int64
}

func DefaultPipelineConfig() PipelineConfig {
	return PipelineConfig{
		ChartBufferBytes: 8 << 20,
		Entities:         256,
		StatePaths:       200_000,
		StateCells:       1_000_000,
		StateBytes:       64 << 20,
	}
}

type stageEntry struct {
	tsMS     int
	kind     string
	metric   string
	series   string
	identity string
	number   float64
	row      []float64
	snapshot any
	size     int
}

type prefixEntry struct {
	point    RawPoint
	payloads map[string]map[string]any
}

type rawLane struct {
	count      int
	gauges     map[[4]string]*GaugeSeries
	gaugeOrder []string
	trees      map[[3]string]*SparseDetailTree
	treeOrder  []string
	opened     map[[4]string]bool
	dirty      map[[3]string]map[int]bool
	dirtyOrder []string
	timestamps []string
}

type predecessor struct {
	ts  int
	row []float64
}

// iopsPending 已完成适配、等待更早相邻样本到达的 IO 样本。syscr/syscw 为
// 累计计数器，逐条适配只能得到首点 0；真实 IOPS 需要与更早样本差分。
type iopsPending struct {
	point    RawPoint
	payloads map[string]map[string]any
	stamp    float64
	byteSize int
	syscr    float64
	syscw    float64
	hasSyscr bool
	hasSyscw bool
}

// ChartPipeline 单图单遍管线：Push 消费记录、Drain 出批末增量帧、Finish 收尾。
type ChartPipeline struct {
	chart    ChartRequest
	settings PipelineConfig

	start, end float64
	lower      float64
	cluster    string

	lastSeen map[[3]string]float64
	decided  string

	positions   map[float64]bool
	prefix      []prefixEntry
	prefixBytes int

	rawLane *rawLane
	budget  *StateBudget

	pendingIO    map[string]*iopsPending
	pendingOrder []string

	axis        *BucketAxis
	accumulator *ChartBucketAccumulator

	stage            map[int][]*stageEntry
	histPredecessors map[[2]string]predecessor
	summaries        []map[string]any
	coveredUntil     string
	finished         bool
}

func NewChartPipeline(chart ChartRequest, cfg PipelineConfig) (*ChartPipeline, error) {
	start, err := Instant(chart.From)
	if err != nil {
		return nil, err
	}
	end, err := Instant(chart.To)
	if err != nil {
		return nil, err
	}
	lower := start
	if cfg.Since != "" {
		sinceEpoch, err := Instant(cfg.Since)
		if err != nil {
			return nil, err
		}
		if sinceEpoch > lower {
			lower = sinceEpoch
		}
	}
	decided := ""
	if chart.Mode == RepresentationRaw || chart.Mode == RepresentationBucket {
		decided = chart.Mode
	}
	count := (chartTargetPoints(chart, cfg.MaxPoints) / 2)
	if count < 1 {
		count = 1
	}
	budget := NewStateBudget(DetailLimits{Paths: cfg.StatePaths, Cells: cfg.StateCells, StateBytes: cfg.StateBytes})
	if err := budget.Reserve(0, 0, int64(count*64)); err != nil {
		return nil, err
	}
	p := &ChartPipeline{
		chart:            chart,
		settings:         cfg,
		start:            start,
		end:              end,
		lower:            lower,
		cluster:          cfg.Cluster,
		lastSeen:         map[[3]string]float64{},
		decided:          decided,
		positions:        map[float64]bool{},
		rawLane:          &rawLane{count: count, gauges: map[[4]string]*GaugeSeries{}, trees: map[[3]string]*SparseDetailTree{}, opened: map[[4]string]bool{}, dirty: map[[3]string]map[int]bool{}},
		budget:           budget,
		pendingIO:        map[string]*iopsPending{},
		stage:            map[int][]*stageEntry{},
		histPredecessors: map[[2]string]predecessor{},
	}
	if chart.BucketWidthMS != nil && *chart.BucketWidthMS > 0 {
		axis, err := NewBucketAxis(*chart.BucketWidthMS)
		if err != nil {
			return nil, err
		}
		p.axis = axis
		acc, err := NewChartBucketAccumulator(axis, specsFor(chart.Outputs))
		if err != nil {
			return nil, err
		}
		p.accumulator = acc
	}
	return p, nil
}

func chartTargetPoints(chart ChartRequest, maxPoints *int) int {
	if chart.TargetPoints != nil && *chart.TargetPoints > 0 {
		return *chart.TargetPoints
	}
	if maxPoints != nil && *maxPoints > 0 {
		return *maxPoints
	}
	return 100
}

// ChartID 图标识。
func (p *ChartPipeline) ChartID() string { return p.chart.ChartID }

// Representation 当前表示（空 = 未判定）。
func (p *ChartPipeline) Representation() string { return p.decided }

// BucketWidthMS 图桶宽（nil 表示未配置）。
func (p *ChartPipeline) BucketWidthMS() *int { return p.chart.BucketWidthMS }

// TargetPoints 目标点数（nil 表示未配置）。
func (p *ChartPipeline) TargetPoints() *int { return p.chart.TargetPoints }

// CoveredUntil 收尾后的数据视界（空 = 未收尾）。
func (p *ChartPipeline) CoveredUntil() string { return p.coveredUntil }

// Push 单条记录入管线（对齐 ChartPipeline.push）。
func (p *ChartPipeline) Push(point *RawPoint, raw map[string]any, byteSize int) error {
	if p.finished {
		return newProtocolError("chart_already_finished")
	}
	if _, ok := collectors.Registry[point.Collector]; !ok {
		return newProtocolError("unknown_collector")
	}
	identity := [3]string{point.Collector, point.Cluster, point.Host}
	stamp, err := Instant(point.Time)
	if err != nil {
		return err
	}
	previous, seen := p.lastSeen[identity]
	if seen && stamp > previous {
		return newProtocolError("raw_order")
	}
	if seen && stamp == previous {
		return nil
	}
	p.lastSeen[identity] = stamp
	if len(p.lastSeen) > p.settings.Entities {
		return newProtocolError("entity_budget")
	}
	source := raw
	if source == nil {
		source = RawPointToMap(point)
	}
	payloads := AdaptRawToMonitorData([]map[string]any{source})
	if p.tracksIops(point) {
		return p.pushIops(point, payloads, stamp, byteSize)
	}
	if stamp < p.lower {
		p.recordPredecessors(payloads, stamp, point.Host)
		return nil
	}
	return p.deliver(point, payloads, stamp, byteSize)
}

// deliver 按当前表示判定交付样本（前缀缓冲 / raw 车道 / 桶暂存）。
func (p *ChartPipeline) deliver(point *RawPoint, payloads map[string]map[string]any, stamp float64, byteSize int) error {
	switch p.decided {
	case "":
		return p.bufferPrefix(point, payloads, stamp, byteSize)
	case RepresentationRaw:
		return p.feedRaw(point, payloads, stamp)
	default:
		return p.feedStage(payloads, stamp, point.Host)
	}
}

// tracksIops 仅 new_io_usage 的 job_io 图需要管线侧计数器差分。
func (p *ChartPipeline) tracksIops(point *RawPoint) bool {
	if point.Collector != "new_io_usage" {
		return false
	}
	_, ok := p.chart.Outputs["job_io"]
	return ok
}

// pushIops 延迟交付 new_io_usage 样本：样本到达时先与更早的挂起样本差分，
// 得出挂起样本的 read_iops/write_iops 后再交付；当前样本成为新的挂起样本。
// 无更早前驱（窗口内最旧样本）时保持 null，不冒充 0。
func (p *ChartPipeline) pushIops(point *RawPoint, payloads map[string]map[string]any, stamp float64, byteSize int) error {
	key := strings.Join([]string{point.Collector, point.Cluster, point.Host}, "\x1f")
	syscr, hasSyscr := jobTotalCounter(point, "syscr")
	syscw, hasSyscw := jobTotalCounter(point, "syscw")
	if previous := p.pendingIO[key]; previous != nil {
		delete(p.pendingIO, key)
		if value, ok := iopsValue(previous.payloads); ok {
			value["read_iops"] = iopsColumn(previous.syscr, previous.hasSyscr, syscr, hasSyscr, previous.stamp, stamp)
			value["write_iops"] = iopsColumn(previous.syscw, previous.hasSyscw, syscw, hasSyscw, previous.stamp, stamp)
		}
		if err := p.deliver(&previous.point, previous.payloads, previous.stamp, previous.byteSize); err != nil {
			return err
		}
	}
	if stamp < p.lower {
		p.recordPredecessors(payloads, stamp, point.Host)
		return nil
	}
	clearIops(payloads)
	if !containsStr(p.pendingOrder, key) {
		p.pendingOrder = append(p.pendingOrder, key)
	}
	p.pendingIO[key] = &iopsPending{
		point: *point, payloads: payloads, stamp: stamp, byteSize: byteSize,
		syscr: syscr, syscw: syscw, hasSyscr: hasSyscr, hasSyscw: hasSyscw,
	}
	return nil
}

// flushIops 收尾交付全部挂起样本：它们没有更早的相邻样本，IOPS 保持 null。
func (p *ChartPipeline) flushIops() error {
	for _, key := range p.pendingOrder {
		entry := p.pendingIO[key]
		if entry == nil {
			continue
		}
		if err := p.deliver(&entry.point, entry.payloads, entry.stamp, entry.byteSize); err != nil {
			return err
		}
	}
	p.pendingIO = map[string]*iopsPending{}
	p.pendingOrder = nil
	return nil
}

// iopsValue 定位 job_io payload 的 value 字典。
func iopsValue(payloads map[string]map[string]any) (map[string]any, bool) {
	payload := payloads["job_io"]
	if payload == nil {
		return nil, false
	}
	value, ok := payload["value"].(map[string]any)
	return value, ok
}

// clearIops 置空单条样本的 IOPS 叶子（键保留）：逐条适配的首点 0 不是真实
// 速率，真实值由 pushIops 在更早样本到达后注入。
func clearIops(payloads map[string]map[string]any) {
	value, ok := iopsValue(payloads)
	if !ok {
		return
	}
	value["read_iops"] = []any{nil}
	value["write_iops"] = []any{nil}
}

// jobTotalCounter 读取 job_total 下的累计计数器（缺失/非数返回 false）。
func jobTotalCounter(point *RawPoint, key string) (float64, bool) {
	total, _ := point.Data["job_total"].(map[string]any)
	if total == nil {
		return 0, false
	}
	return pythonNumberStrict(total[key])
}

// iopsColumn 累计计数器差分 → 单点 IOPS 列；任一侧缺失时为 null，时间倒置/
// 计数器回绕记 0（对齐 iopsFromCounters 的重置钳制）。
func iopsColumn(newer float64, hasNewer bool, older float64, hasOlder bool, newerStamp, olderStamp float64) []any {
	if !hasNewer || !hasOlder {
		return []any{nil}
	}
	elapsed := newerStamp - olderStamp
	delta := newer - older
	if elapsed <= 0 || delta < 0 {
		return []any{0.0}
	}
	return []any{delta / elapsed}
}

// PushAggregated 聚合分支注入：min/max 双流同 ts 是同一桶的两个聚合方向，不做快照去重。
func (p *ChartPipeline) PushAggregated(point *RawPoint, raw map[string]any, byteSize int) error {
	if p.finished {
		return newProtocolError("chart_already_finished")
	}
	if _, ok := collectors.Registry[point.Collector]; !ok {
		return newProtocolError("unknown_collector")
	}
	identity := [3]string{point.Collector, point.Cluster, point.Host}
	previous, seen := p.lastSeen[identity]
	if !seen && len(p.lastSeen) >= p.settings.Entities {
		return newProtocolError("entity_budget")
	}
	stamp, err := Instant(point.Time)
	if err != nil {
		return err
	}
	if !seen || stamp > previous {
		p.lastSeen[identity] = stamp
	}
	source := raw
	if source == nil {
		source = RawPointToMap(point)
	}
	payloads := AdaptRawToMonitorData([]map[string]any{source})
	if stamp < p.lower {
		return nil
	}
	if p.decided == "" {
		p.decided = RepresentationRaw
	}
	if p.decided != RepresentationRaw {
		return newProtocolError("aggregated_requires_raw")
	}
	return p.feedRaw(point, payloads, stamp)
}

// Drain 批末输出：pending/bucket 无增量帧（分桶帧只在流结束产出一次）。
func (p *ChartPipeline) Drain() ([]byte, error) {
	if p.decided != RepresentationRaw {
		return nil, nil
	}
	return p.emitRaw(false)
}

// Finish 收尾：前缀判定落地、输出剩余帧（可重复调用返回空）。
func (p *ChartPipeline) Finish() ([]byte, error) {
	if p.finished {
		return nil, nil
	}
	p.finished = true
	if err := p.flushIops(); err != nil {
		return nil, err
	}
	if p.decided == "" {
		p.decided = RepresentationRaw
	}
	buffered := p.prefix
	p.prefix = nil
	p.prefixBytes = 0
	p.positions = map[float64]bool{}
	if p.decided == RepresentationRaw {
		for _, entry := range buffered {
			stamp, err := Instant(entry.point.Time)
			if err != nil {
				return nil, err
			}
			if err := p.feedRaw(&entry.point, entry.payloads, stamp); err != nil {
				return nil, err
			}
		}
		return p.emitRaw(true)
	}
	for _, entry := range buffered {
		stamp, err := Instant(entry.point.Time)
		if err != nil {
			return nil, err
		}
		if err := p.feedStage(entry.payloads, stamp, entry.point.Host); err != nil {
			return nil, err
		}
	}
	return p.replayStage()
}

func (p *ChartPipeline) bufferPrefix(point *RawPoint, payloads map[string]map[string]any, stamp float64, byteSize int) error {
	p.positions[stamp] = true
	p.prefix = append(p.prefix, prefixEntry{point: *point, payloads: payloads})
	if byteSize > 0 {
		p.prefixBytes += byteSize
	} else {
		size, err := jsonByteSize(RawPointToMap(point))
		if err != nil {
			return err
		}
		p.prefixBytes += size
	}
	target := 0
	if p.chart.TargetPoints != nil {
		target = *p.chart.TargetPoints
	}
	if len(p.positions) > target {
		p.decided = RepresentationBucket
	} else if p.prefixBytes >= p.settings.ChartBufferBytes {
		p.decided = RepresentationRaw
	} else {
		return nil
	}
	buffered := p.prefix
	p.prefix = nil
	p.prefixBytes = 0
	p.positions = map[float64]bool{}
	for _, entry := range buffered {
		stamp, err := Instant(entry.point.Time)
		if err != nil {
			return err
		}
		if p.decided == RepresentationRaw {
			if err := p.feedRaw(&entry.point, entry.payloads, stamp); err != nil {
				return err
			}
		} else {
			if err := p.feedStage(entry.payloads, stamp, entry.point.Host); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *ChartPipeline) recordPredecessors(payloads map[string]map[string]any, stamp float64, host string) error {
	tsMS := int(stamp * 1000)
	for _, output := range p.chart.OrderedOutputs() {
		payload := payloads[output]
		if len(payload) == 0 {
			continue
		}
		value, ok := payload["value"].(map[string]any)
		if !ok {
			continue
		}
		for _, metric := range histogramMetrics[output] {
			rows, ok := value[metric].([]any)
			if !ok || len(rows) == 0 {
				continue
			}
			first, ok := rows[0].([]any)
			if !ok || len(first) == 0 {
				continue
			}
			if err := p.storePredecessor(metric, host, tsMS, first); err != nil {
				return err
			}
		}
		if output == "job_fsmeta" {
			if hists, ok := value["latency_hist"].(map[string]any); ok {
				for _, op := range sortedKeys(hists) {
					rows, ok := hists[op].([]any)
					if !ok || len(rows) == 0 {
						continue
					}
					first, ok := rows[0].([]any)
					if !ok || len(first) == 0 {
						continue
					}
					if err := p.storePredecessor("latency_hist", host+"\x00"+op, tsMS, first); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (p *ChartPipeline) storePredecessor(metric, series string, tsMS int, row []any) error {
	cells, err := RowFromAny(row)
	if err != nil {
		return newProtocolError("invalid_histogram_row")
	}
	key := [2]string{metric, series}
	current, ok := p.histPredecessors[key]
	if !ok || tsMS > current.ts {
		p.histPredecessors[key] = predecessor{ts: tsMS, row: cells}
	}
	return nil
}

func (p *ChartPipeline) feedStage(payloads map[string]map[string]any, stamp float64, host string) error {
	if p.axis == nil || p.accumulator == nil {
		return newProtocolError("bucket_mode_requires_width")
	}
	tsMS := int(stamp * 1000)
	bucketID := p.axis.BucketID(tsMS)
	entries := p.stage[bucketID]
	for _, output := range p.chart.OrderedOutputs() {
		payload := payloads[output]
		if len(payload) == 0 || !pythonTruthy(payload["timestamp"]) {
			continue
		}
		value := payload["value"]
		for _, metric := range scalarMetrics[output] {
			if number, ok := scalarLeaf(value, output, metric); ok {
				if err := p.stageEntry(&entries, tsMS, "value", metric, "", "", number, nil, nil); err != nil {
					return err
				}
			}
		}
		for _, metric := range counterMetrics[output] {
			if number, ok := scalarLeaf(value, output, metric); ok {
				if err := p.stageEntry(&entries, tsMS, "value", metric, "", "", number, nil, nil); err != nil {
					return err
				}
			}
		}
		source, _ := value.(map[string]any)
		for _, metric := range histogramMetrics[output] {
			if source == nil {
				continue
			}
			rows, ok := source[metric].([]any)
			if !ok || len(rows) == 0 {
				continue
			}
			first, ok := rows[0].([]any)
			if !ok || len(first) == 0 {
				continue
			}
			row, err := RowFromAny(first)
			if err != nil {
				return newProtocolError("invalid_histogram_row")
			}
			if err := p.stageEntry(&entries, tsMS, "histogram", metric, host, "", 0, row, nil); err != nil {
				return err
			}
		}
		for _, metric := range detailMetrics[output] {
			if source == nil {
				continue
			}
			snapshot, exists := source[metric]
			if !exists || snapshot == nil {
				continue
			}
			if err := p.stageEntry(&entries, tsMS, "detail", metric, "", "snapshot", 0, nil, snapshot); err != nil {
				return err
			}
		}
		if output == "job_fsmeta" && source != nil {
			if hists, ok := source["latency_hist"].(map[string]any); ok {
				for _, op := range sortedKeys(hists) {
					rows, ok := hists[op].([]any)
					if !ok || len(rows) == 0 {
						continue
					}
					first, ok := rows[0].([]any)
					if !ok || len(first) == 0 {
						continue
					}
					row, err := RowFromAny(first)
					if err != nil {
						return newProtocolError("invalid_histogram_row")
					}
					if err := p.stageEntry(&entries, tsMS, "histogram", "latency_hist", host+"\x00"+op, "", 0, row, nil); err != nil {
						return err
					}
				}
			}
		}
		if output == "job_gpu" {
			if summary, ok := payload["summary"].(map[string]any); ok {
				for _, metric := range gpuScalars {
					// adapt 后 avg_* 是单元素列表（[v]），gpu_count/total_gpu_mem_bytes
					// 仍是标量；两种形态都要入桶，否则 bucket 轮的 GPU 面板没有序列。
					if number, ok := pythonScalarLeaf(summary[metric]); ok {
						if err := p.stageEntry(&entries, tsMS, "value", metric, "", "", number, nil, nil); err != nil {
							return err
						}
					}
				}
				if devices, exists := payload["devices"]; exists && devices != nil {
					if err := p.stageEntry(&entries, tsMS, "detail", "devices", "", "snapshot", 0, nil, devices); err != nil {
						return err
					}
				}
			}
		}
	}
	p.stage[bucketID] = entries
	return nil
}

func (p *ChartPipeline) stageEntry(entries *[]*stageEntry, tsMS int, kind, metric, series, identity string, number float64, row []float64, snapshot any) error {
	size := 0
	switch kind {
	case "histogram":
		size = 64 + 8*len(row)
	case "value":
		size = 32
	default:
		computed, err := jsonByteSize(snapshot)
		if err != nil {
			return err
		}
		size = computed
	}
	cells := 0
	if kind == "value" {
		cells = 1
	}
	if err := p.budget.Reserve(0, cells, int64(size)); err != nil {
		return err
	}
	*entries = append(*entries, &stageEntry{
		tsMS: tsMS, kind: kind, metric: metric, series: series,
		identity: identity, number: number, row: row, snapshot: snapshot, size: size,
	})
	return nil
}

// scalarLeaf 标量/计数器叶子的取值：cpu/mem 为匿名单值数组，其余在 value dict。
func scalarLeaf(value any, output, metric string) (float64, bool) {
	if output == "job_cpu" || output == "job_mem" {
		if list, ok := value.([]any); ok && len(list) > 0 {
			if number, ok := pythonNumberStrict(list[0]); ok {
				return number, true
			}
		}
		return 0, false
	}
	if dict, ok := value.(map[string]any); ok {
		if series, ok := dict[metric].([]any); ok && len(series) > 0 {
			if number, ok := pythonNumberStrict(series[0]); ok {
				return number, true
			}
		}
	}
	return 0, false
}

// pythonNumberStrict 对齐 isinstance(v, (int,float)) and not isinstance(v, bool)。
func pythonNumberStrict(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

// pythonScalarLeaf 取 adapt 后的标量叶子：原始标量与单元素列表（[v]）都接受。
// GPU summary 的 avg_* 经 appendOr 变成 [v]，静态量 gpu_count 等仍是标量。
func pythonScalarLeaf(v any) (float64, bool) {
	if number, ok := pythonNumberStrict(v); ok {
		return number, true
	}
	if list, ok := v.([]any); ok && len(list) == 1 {
		return pythonNumberStrict(list[0])
	}
	return 0, false
}

func (p *ChartPipeline) replayStage() ([]byte, error) {
	if p.axis == nil || p.accumulator == nil {
		return nil, newProtocolError("bucket_mode_requires_width")
	}
	predecessorKeys := make([][2]string, 0, len(p.histPredecessors))
	for key := range p.histPredecessors {
		predecessorKeys = append(predecessorKeys, key)
	}
	sort.Slice(predecessorKeys, func(i, j int) bool {
		if predecessorKeys[i][0] != predecessorKeys[j][0] {
			return predecessorKeys[i][0] < predecessorKeys[j][0]
		}
		return predecessorKeys[i][1] < predecessorKeys[j][1]
	})
	for _, key := range predecessorKeys {
		entry := p.histPredecessors[key]
		if err := p.accumulator.SetHistogramPredecessor(key[0], entry.row, entry.ts, key[1]); err != nil {
			return nil, newProtocolError("invalid_histogram_predecessor")
		}
	}
	var summaries []map[string]any
	bucketIDs := make([]int, 0, len(p.stage))
	for id := range p.stage {
		bucketIDs = append(bucketIDs, id)
	}
	sort.Ints(bucketIDs)
	for _, bucketID := range bucketIDs {
		entries := p.stage[bucketID]
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].tsMS < entries[j].tsMS })
		for _, entry := range entries {
			closed, err := p.applyEntry(entry)
			if err != nil {
				return nil, newProtocolError("invalid_bucket_sample")
			}
			summaries = append(summaries, closed...)
		}
	}
	summaries = append(summaries, p.accumulator.Flush()...)
	p.stage = map[int][]*stageEntry{}
	p.histPredecessors = map[[2]string]predecessor{}
	p.summaries = summaries
	p.resolveCoveredUntil()
	return p.emitBucketFrames(summaries)
}

func (p *ChartPipeline) applyEntry(entry *stageEntry) ([]map[string]any, error) {
	switch entry.kind {
	case "value":
		return p.accumulator.AddValue(entry.tsMS, entry.metric, entry.number)
	case "histogram":
		return p.accumulator.AddHistogram(entry.tsMS, entry.metric, entry.row, entry.series)
	default:
		return p.accumulator.AddDetail(entry.tsMS, entry.metric, entry.identity, entry.snapshot, entry.size)
	}
}

func (p *ChartPipeline) resolveCoveredUntil() {
	if len(p.summaries) == 0 {
		p.coveredUntil = p.chart.To
		return
	}
	last := p.summaries[len(p.summaries)-1]
	bucketStart := last["bucket_start"].(int)
	bucketEnd := bucketStart + p.axis.BucketWidthMS
	if bucketEnd > int(p.end*1000) {
		last[MetaTailIncomplete] = true
		last["incomplete"] = true
		p.coveredUntil = isoFormatUTC(float64(bucketStart) / 1000)
	} else {
		p.coveredUntil = p.chart.To
	}
}

func (p *ChartPipeline) emitBucketFrames(summaries []map[string]any) ([]byte, error) {
	var chunks []byte
	kinds := map[string]string{}
	for _, name := range p.accumulator.specOrder {
		kinds[name] = p.accumulator.specs[name].Kind
	}
	stamps := make([]any, len(summaries))
	bucketStarts := make([]int, len(summaries))
	for i, summary := range summaries {
		start := summary["bucket_start"].(int)
		bucketStarts[i] = start
		stamps[i] = isoFormatUTC(float64(start) / 1000)
	}
	outputs := p.chart.OrderedOutputs()
	order := bucketMetricOrder(p.chart.Outputs, outputs)
	for _, output := range outputs {
		metrics := order[output]
		columns := map[string][]any{}
		for _, name := range metrics {
			column := make([]any, len(summaries))
			for i, summary := range summaries {
				column[i] = bucketLeaf(metricOf(summary, name), kinds[name])
			}
			columns[name] = column
		}
		rowBytes := rowBytesFor(metrics, columns, len(stamps))
		batchStart := 0
		for batchStart < len(stamps) {
			batchEnd := growBatch(rowBytes, batchStart)
			valuePayload := map[string]any{}
			for _, name := range metrics {
				slice := columns[name][batchStart:batchEnd]
				hasValue := false
				for _, item := range slice {
					if item != nil {
						hasValue = true
						break
					}
				}
				if hasValue {
					valuePayload[name] = slice
				}
			}
			mode := "merge"
			if batchStart == 0 {
				mode = "replace"
			}
			header := map[string]any{
				"output":  output,
				"section": p.chart.Outputs[output],
				"mode":    mode,
				"entity": map[string]any{
					"collector": collectorFor(output),
					"cluster":   p.cluster,
					"host":      "",
				},
				"aggregation":      "raw",
				MetaChartID:        p.chart.ChartID,
				MetaRepresentation: RepresentationBucket,
				MetaBucketWidthMS:  p.chart.BucketWidthMS,
				"payload": map[string]any{
					"timestamp": stamps[batchStart:batchEnd],
					"value":     valuePayload,
				},
			}
			if batchEnd == len(stamps) && len(summaries) > 0 && pythonTruthy(summaries[batchEnd-1][MetaTailIncomplete]) {
				header[MetaTailIncomplete] = true
			}
			if err := sectionFrames(header, func(frame []byte) error {
				chunks = append(chunks, frame...)
				return nil
			}); err != nil {
				return nil, err
			}
			batchStart = batchEnd
		}
	}
	return chunks, nil
}

func rowBytesFor(metrics []string, columns map[string][]any, total int) []int {
	out := make([]int, total)
	for index := 0; index < total; index++ {
		sum := 0
		for _, name := range metrics {
			size, err := jsonByteSize(columns[name][index])
			if err != nil {
				size = 0
			}
			sum += size + 1
		}
		out[index] = sum + 40
	}
	return out
}

func growBatch(rowBytes []int, start int) int {
	room := FrameBytes - 16*1024
	total := len(rowBytes)
	if start >= total {
		return total
	}
	used := rowBytes[start]
	end := start + 1
	for end < total && used+rowBytes[end] <= room {
		used += rowBytes[end]
		end++
	}
	return end
}

func metricOf(summary map[string]any, name string) any {
	metrics, ok := summary["metrics"].(map[string]any)
	if !ok {
		return nil
	}
	return metrics[name]
}

func bucketLeaf(raw any, kind string) any {
	if raw == nil {
		return nil
	}
	if kind == KindHistogram {
		if dict, ok := raw.(map[string]any); ok {
			if value, exists := dict["value"]; exists {
				return value
			}
		}
		return nil
	}
	if kind == KindDetail {
		if dict, ok := raw.(map[string]any); ok && len(dict) > 0 {
			keys := sortedKeys(dict)
			return dict[keys[0]]
		}
		return nil
	}
	return raw
}

// gaugeSource 返回 gauge 叶子的容器：job_gpu 的标量在 summary 下（devices/静态量
// 留在稀疏树），其余 output 在 value 下。与 stripGauges 共用同一判定，避免两边漂移。
func gaugeSource(output string, payload map[string]any) (map[string]any, bool) {
	field := "value"
	if output == "job_gpu" {
		field = "summary"
	}
	source, ok := payload[field].(map[string]any)
	return source, ok
}

func (p *ChartPipeline) gaugeValues(output string, payload map[string]any) map[string]float64 {
	if output == "job_cpu" || output == "job_mem" {
		if list, ok := payload["value"].([]any); ok && len(list) > 0 {
			if number, ok := pythonNumberStrict(list[0]); ok {
				return map[string]float64{"": number}
			}
		}
		return map[string]float64{}
	}
	leaves, ok := gaugeLeaves[output]
	if !ok || leaves == nil {
		return map[string]float64{}
	}
	source, ok := gaugeSource(output, payload)
	if !ok {
		return map[string]float64{}
	}
	result := map[string]float64{}
	for _, leaf := range leaves {
		if series, ok := source[leaf].([]any); ok && len(series) > 0 {
			if number, ok := pythonNumberStrict(series[0]); ok {
				result[leaf] = number
			}
		}
	}
	return result
}

func (p *ChartPipeline) stripGauges(output string, payload map[string]any) map[string]any {
	if output == "job_cpu" || output == "job_mem" {
		return nil
	}
	leaves, ok := gaugeLeaves[output]
	if !ok || leaves == nil {
		return payload
	}
	source, ok := gaugeSource(output, payload)
	if !ok {
		return payload
	}
	remaining := map[string]any{}
	for key, item := range source {
		if !containsStr(leaves, key) {
			remaining[key] = item
		}
	}
	field := "value"
	if output == "job_gpu" {
		field = "summary"
	}
	out := map[string]any{}
	for k, v := range payload {
		out[k] = v
	}
	if len(remaining) == 0 {
		delete(out, field)
	} else {
		out[field] = remaining
	}
	// 只剩 timestamp 时没有可入树的叶子（devices/summary 静态量都不存在），跳过。
	if len(out) <= 1 {
		return nil
	}
	return out
}

func (p *ChartPipeline) feedRaw(point *RawPoint, payloads map[string]map[string]any, stamp float64) error {
	lane := p.rawLane
	for _, output := range p.chart.OrderedOutputs() {
		payload := payloads[output]
		if len(payload) == 0 || !pythonTruthy(payload["timestamp"]) {
			continue
		}
		gauges := p.gaugeValues(output, payload)
		entity := [3]string{output, point.Cluster, point.Host}
		for leaf, gaugeValue := range gauges {
			key := [4]string{output, point.Cluster, point.Host, leaf}
			series := lane.gauges[key]
			if series == nil {
				if err := p.budget.Reserve(1, lane.count*2, int64(lane.count*64)); err != nil {
					return err
				}
				series = NewGaugeSeries(p.start, p.end, lane.count)
				lane.gauges[key] = series
				entityKey := strings.Join(entity[:], "\x1f")
				if !containsStr(lane.gaugeOrder, entityKey) {
					lane.gaugeOrder = append(lane.gaugeOrder, entityKey)
				}
			}
			value := gaugeValue
			series.Add(stamp, &value)
			index := BucketIndex(stamp, p.start, p.end, lane.count)
			if lane.dirty[entity] == nil {
				lane.dirty[entity] = map[int]bool{}
				entityKey := strings.Join(entity[:], "\x1f")
				if !containsStr(lane.dirtyOrder, entityKey) {
					lane.dirtyOrder = append(lane.dirtyOrder, entityKey)
				}
			}
			lane.dirty[entity][index] = true
		}
		nonGauge := p.stripGauges(output, payload)
		if nonGauge != nil {
			tree := lane.trees[entity]
			if tree == nil {
				tree = NewSparseDetailTree(p.start, p.end, lane.count, p.budget)
				lane.trees[entity] = tree
				entityKey := strings.Join(entity[:], "\x1f")
				if !containsStr(lane.treeOrder, entityKey) {
					lane.treeOrder = append(lane.treeOrder, entityKey)
				}
			}
			if err := tree.Add(stamp, nonGauge); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *ChartPipeline) emitRaw(final bool) ([]byte, error) {
	lane := p.rawLane
	var chunks []byte
	if lane.timestamps == nil {
		lane.timestamps = BucketTimestamps(p.start, p.end, lane.count)
	}
	timestamps := lane.timestamps
	groups := map[[3]string]map[string]*GaugeSeries{}
	groupKeys := []string{}
	appendGroup := func(entityKey string) {
		parts := strings.Split(entityKey, "\x1f")
		entity := [3]string{parts[0], parts[1], parts[2]}
		if _, ok := groups[entity]; !ok {
			groups[entity] = map[string]*GaugeSeries{}
			groupKeys = append(groupKeys, entityKey)
		}
	}
	for key, series := range lane.gauges {
		appendGroup(strings.Join([]string{key[0], key[1], key[2]}, "\x1f"))
		groups[[3]string{key[0], key[1], key[2]}][key[3]] = series
	}
	if len(lane.gaugeOrder) > 0 {
		groupKeys = append([]string{}, lane.gaugeOrder...)
	}
	indicesByEntity := map[[3]string][]int{}
	if final {
		for entity := range groups {
			indices := make([]int, lane.count)
			for i := range indices {
				indices[i] = i
			}
			indicesByEntity[entity] = indices
		}
	} else {
		dirtyKeys := []string{}
		dirtyEntities := map[string][3]string{}
		for _, key := range lane.dirtyOrder {
			parts := strings.Split(key, "\x1f")
			entity := [3]string{parts[0], parts[1], parts[2]}
			if len(lane.dirty[entity]) == 0 || groups[entity] == nil {
				continue
			}
			dirtyKeys = append(dirtyKeys, key)
			dirtyEntities[key] = entity
		}
		for _, key := range dirtyKeys {
			entity := dirtyEntities[key]
			indices := make([]int, 0, len(lane.dirty[entity]))
			for index := range lane.dirty[entity] {
				indices = append(indices, index)
			}
			sort.Ints(indices)
			indicesByEntity[entity] = indices
		}
	}
	lane.dirty = map[[3]string]map[int]bool{}
	lane.dirtyOrder = nil
	for _, key := range groupKeys {
		parts := strings.Split(key, "\x1f")
		entity := [3]string{parts[0], parts[1], parts[2]}
		indices, ok := indicesByEntity[entity]
		if !ok {
			continue
		}
		leaves := groups[entity]
		output, cluster, host := entity[0], entity[1], entity[2]
		stamps := make([]any, len(indices))
		for i, index := range indices {
			stamps[i] = timestamps[index]
		}
		built := map[string]map[string]any{}
		for leaf, series := range leaves {
			built[leaf] = series.Payload()
		}
		var single map[string]any
		if len(leaves) == 1 {
			if series, ok := leaves[""]; ok {
				single = series.Payload()
			}
		}
		for _, agg := range []string{"min", "max"} {
			var payloadValue any
			if single != nil {
				values := make([]any, len(indices))
				for i, index := range indices {
					values[i] = single[agg].([]any)[index]
				}
				payloadValue = values
			} else {
				valueMap := map[string]any{}
				for leaf, seriesPayload := range built {
					values := make([]any, len(indices))
					for i, index := range indices {
						values[i] = seriesPayload[agg].([]any)[index]
					}
					valueMap[leaf] = values
				}
				payloadValue = valueMap
			}
			mode := "replace"
			if lane.opened[[4]string{output, cluster, host, agg}] {
				mode = "merge"
			}
			header := map[string]any{
				"output":  output,
				"section": p.chart.Outputs[output],
				"mode":    mode,
				"entity": map[string]any{
					"collector": collectorFor(output),
					"cluster":   cluster,
					"host":      host,
				},
				"aggregation":      agg,
				MetaChartID:        p.chart.ChartID,
				MetaRepresentation: RepresentationRaw,
				"payload": map[string]any{
					"timestamp": stamps,
					"value":     payloadValue,
				},
			}
			lane.opened[[4]string{output, cluster, host, agg}] = true
			if err := sectionFrames(header, func(frame []byte) error {
				chunks = append(chunks, frame...)
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	treeKeys := append([]string{}, lane.treeOrder...)
	treeByKey := map[string][3]string{}
	for _, key := range treeKeys {
		parts := strings.Split(key, "\x1f")
		treeByKey[key] = [3]string{parts[0], parts[1], parts[2]}
	}
	for _, key := range treeKeys {
		entity := treeByKey[key]
		tree := lane.trees[entity]
		output, cluster, host := entity[0], entity[1], entity[2]
		header := map[string]any{
			"output":  output,
			"section": p.chart.Outputs[output],
			"mode":    "merge",
			"entity": map[string]any{
				"collector": collectorFor(output),
				"cluster":   cluster,
				"host":      host,
			},
			"aggregation":      "raw",
			MetaChartID:        p.chart.ChartID,
			MetaRepresentation: RepresentationRaw,
		}
		if err := packedSections(header, tree.Patches(false, final), func(frame []byte) error {
			chunks = append(chunks, frame...)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return chunks, nil
}

func sortedKeysStrMap(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
