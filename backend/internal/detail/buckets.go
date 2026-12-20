package detail

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
)

// 桶内合并种类（对齐 detail_buckets.MetricKind/HistogramMode）。
const (
	KindScalar    = "scalar"
	KindCounter   = "counter"
	KindHistogram = "histogram"
	KindDetail    = "detail"

	ModeDiffThenSum = "diff_then_sum"
	ModeSum         = "sum"
)

// ClosedBucketError 向已封存桶写入或重复关闭（确定性拒绝，绝不静默重开/重发）。
type ClosedBucketError struct {
	BucketID int
}

func (e *ClosedBucketError) Error() string { return fmt.Sprintf("closed_bucket:%d", e.BucketID) }

// MetricSpec 单指标的桶内合并种类（HistogramMode 零值等价 diff_then_sum）。
type MetricSpec struct {
	Name          string
	Kind          string
	HistogramMode string
}

func (s MetricSpec) normalizedMode() string {
	if s.HistogramMode == "" {
		return ModeDiffThenSum
	}
	return s.HistogramMode
}

// Validate 对齐 MetricSpec.__post_init__ 的构造校验。
func (s MetricSpec) Validate() error {
	if s.Name == "" {
		return errors.New("empty_metric_name")
	}
	switch s.Kind {
	case KindScalar, KindCounter, KindHistogram, KindDetail:
	default:
		return fmt.Errorf("unknown_metric_kind:%s", s.Kind)
	}
	switch s.normalizedMode() {
	case ModeDiffThenSum, ModeSum:
	default:
		return fmt.Errorf("unknown_histogram_mode:%s", s.HistogramMode)
	}
	if s.Kind != KindHistogram && s.normalizedMode() != ModeDiffThenSum {
		return errors.New("histogram_mode_only_for_histogram")
	}
	return nil
}

// BucketAxis 全局 epoch 对齐的时间桶轴：bucket_id = floor(ts_ms/width)，与查询窗口无关。
type BucketAxis struct {
	BucketWidthMS int
}

func NewBucketAxis(bucketWidthMS int) (*BucketAxis, error) {
	if bucketWidthMS <= 0 {
		return nil, errors.New("bucket_width_ms_must_be_positive")
	}
	return &BucketAxis{BucketWidthMS: bucketWidthMS}, nil
}

// BucketID ts_ms // width（Go 的整除向零取整，这里实现 floor 语义以覆盖负 ts）。
func (a *BucketAxis) BucketID(tsMS int) int {
	w := a.BucketWidthMS
	q := tsMS / w
	if tsMS%w != 0 && tsMS < 0 {
		q--
	}
	return q
}

// BucketStart bucket_id * width。
func (a *BucketAxis) BucketStart(bucketID int) int { return bucketID * a.BucketWidthMS }

type histCell struct {
	baseline []float64
	firstRow []float64
	firstTS  int
	lastRow  []float64
	lastTS   int
	sumRow   []float64
	seenTS   map[int]bool
}

type detailEntry struct {
	ts    int
	value any
	size  int
}

type openBucket struct {
	bucketID    int
	scalars     map[string][2]float64
	hists       map[string]map[string]*histCell
	histOrder   map[string][]string
	details     map[string]map[string]detailEntry
	detailOrder map[string][]string
}

type seriesKey struct {
	metric string
	series string
}

type seriesSample struct {
	ts  int
	row []float64
}

// ChartBucketAccumulator 按 (bucket_id, metric) 累加的单图桶状态机；每桶摘要恰好输出一次。
// 桶关闭由"观察到更大 bucket_id"驱动或 flush 驱动；空桶永不物化。
type ChartBucketAccumulator struct {
	axis      *BucketAxis
	specs     map[string]MetricSpec
	specOrder []string

	open       *openBucket
	maxSeen    *int
	seriesLast map[seriesKey]seriesSample
}

func NewChartBucketAccumulator(axis *BucketAxis, metrics []MetricSpec) (*ChartBucketAccumulator, error) {
	specs := map[string]MetricSpec{}
	order := make([]string, 0, len(metrics))
	for _, spec := range metrics {
		if err := spec.Validate(); err != nil {
			return nil, err
		}
		if _, dup := specs[spec.Name]; dup {
			return nil, fmt.Errorf("duplicate_metric:%s", spec.Name)
		}
		specs[spec.Name] = spec
		order = append(order, spec.Name)
	}
	if len(specs) == 0 {
		return nil, errors.New("empty_metrics")
	}
	return &ChartBucketAccumulator{axis: axis, specs: specs, specOrder: order, seriesLast: map[seriesKey]seriesSample{}}, nil
}

// OpenBucketID 当前开放桶 id（nil 表示无）。
func (a *ChartBucketAccumulator) OpenBucketID() *int {
	if a.open == nil {
		return nil
	}
	id := a.open.bucketID
	return &id
}

// AddValue 标量/计数器样本入桶（计数器同为 min/max）。
func (a *ChartBucketAccumulator) AddValue(tsMS int, metric string, value float64) ([]map[string]any, error) {
	if _, err := a.spec(metric, KindScalar, KindCounter); err != nil {
		return nil, err
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, errors.New("scalar_value_invalid")
	}
	closed, bucket, err := a.route(tsMS)
	if err != nil {
		return nil, err
	}
	pair, ok := bucket.scalars[metric]
	if !ok {
		pair = [2]float64{value, value}
	} else {
		pair = [2]float64{math.Min(pair[0], value), math.Max(pair[1], value)}
	}
	bucket.scalars[metric] = pair
	return closed, nil
}

// AddHistogram 累积直方图样本入桶；series = 流身份（host / host+op_id），按键配对差分。
func (a *ChartBucketAccumulator) AddHistogram(tsMS int, metric string, row []float64, series string) ([]map[string]any, error) {
	spec, err := a.spec(metric, KindHistogram)
	if err != nil {
		return nil, err
	}
	cells, err := validateRow(row)
	if err != nil {
		return nil, err
	}
	key := seriesKey{metric, series}
	last, hasLast := a.seriesLast[key]
	if hasLast && tsMS != last.ts && len(last.row) != len(cells) {
		return nil, errors.New("histogram_row_width_mismatch")
	}
	closed, bucket, err := a.route(tsMS)
	if err != nil {
		return nil, err
	}
	if hasLast && tsMS == last.ts {
		return closed, nil
	}
	bySeries := bucket.hists[metric]
	if bySeries == nil {
		bySeries = map[string]*histCell{}
		bucket.hists[metric] = bySeries
	}
	cell := bySeries[series]
	if cell == nil {
		cell = &histCell{firstTS: tsMS, firstRow: cells, lastTS: tsMS, lastRow: cells}
		if hasLast {
			cell.baseline = last.row
		}
		if spec.normalizedMode() == ModeSum {
			cell.sumRow = append([]float64{}, cells...)
			cell.seenTS = map[int]bool{tsMS: true}
		}
		bySeries[series] = cell
		bucket.histOrder[metric] = append(bucket.histOrder[metric], series)
	} else {
		if tsMS < cell.firstTS {
			cell.firstTS, cell.firstRow = tsMS, cells
		}
		if tsMS > cell.lastTS {
			cell.lastTS, cell.lastRow = tsMS, cells
		}
		if cell.sumRow != nil {
			if cell.seenTS[tsMS] {
				return closed, nil
			}
			cell.seenTS[tsMS] = true
			for i := range cell.sumRow {
				cell.sumRow[i] += cells[i]
			}
		}
	}
	if !hasLast || tsMS > last.ts {
		a.seriesLast[key] = seriesSample{ts: tsMS, row: cells}
	}
	return closed, nil
}

// SetHistogramPredecessor 注入窗口前驱样本（只建立差分基线，不物化桶）。
func (a *ChartBucketAccumulator) SetHistogramPredecessor(metric string, row []float64, tsMS int, series string) error {
	spec, err := a.spec(metric, KindHistogram)
	if err != nil {
		return err
	}
	if spec.normalizedMode() != ModeDiffThenSum {
		return errors.New("predecessor_requires_diff_then_sum")
	}
	cells, err := validateRow(row)
	if err != nil {
		return err
	}
	if a.open != nil && tsMS >= a.axis.BucketStart(a.open.bucketID) {
		return errors.New("predecessor_must_precede_open_bucket")
	}
	key := seriesKey{metric, series}
	last, hasLast := a.seriesLast[key]
	if hasLast && tsMS <= last.ts {
		return nil
	}
	if hasLast && len(last.row) != len(cells) {
		return errors.New("histogram_row_width_mismatch")
	}
	a.seriesLast[key] = seriesSample{ts: tsMS, row: cells}
	return nil
}

// AddDetail 嵌套明细样本：桶内按 identity 替换式快照（更晚 ts 覆盖、同 ts 保留先到者）。
// size=0 时按 JSON 编码字节自动计量（与 Python json.dumps 口径一致）。
func (a *ChartBucketAccumulator) AddDetail(tsMS int, metric, identity string, value any, size int) ([]map[string]any, error) {
	if _, err := a.spec(metric, KindDetail); err != nil {
		return nil, err
	}
	if size <= 0 {
		computed, err := jsonByteSize(value)
		if err != nil {
			return nil, errors.New("detail_value_not_json")
		}
		size = computed
	}
	closed, bucket, err := a.route(tsMS)
	if err != nil {
		return nil, err
	}
	entries := bucket.details[metric]
	if entries == nil {
		entries = map[string]detailEntry{}
		bucket.details[metric] = entries
	}
	current, ok := entries[identity]
	if !ok {
		bucket.detailOrder[metric] = append(bucket.detailOrder[metric], identity)
	}
	if !ok || tsMS > current.ts {
		entries[identity] = detailEntry{ts: tsMS, value: value, size: size}
	}
	return closed, nil
}

// Close 关闭开放桶并返回最终摘要（incomplete=false）。
func (a *ChartBucketAccumulator) Close(bucketID int) (map[string]any, error) {
	bucket, err := a.openBucketFor(bucketID)
	if err != nil {
		return nil, err
	}
	a.open = nil
	return a.emit(bucket, false), nil
}

// Tail 返回开放桶的当前摘要（incomplete=true），不关闭；后续 close() 输出覆盖之。
func (a *ChartBucketAccumulator) Tail(bucketID int) (map[string]any, error) {
	bucket, err := a.openBucketFor(bucketID)
	if err != nil {
		return nil, err
	}
	return deepCopyValue(a.emit(bucket, true)).(map[string]any), nil
}

// Flush 流结束：关闭开放桶（若有）并返回其摘要（恰好 0 或 1 条）。
func (a *ChartBucketAccumulator) Flush() []map[string]any {
	if a.open == nil {
		return nil
	}
	bucket := a.open
	a.open = nil
	return []map[string]any{a.emit(bucket, false)}
}

// SeriesCount 已建立差分基线的直方图流数。
func (a *ChartBucketAccumulator) SeriesCount() int { return len(a.seriesLast) }

// RetainedCells 当前留存的数值单元数（每流基线行 + 开放桶内容）。
func (a *ChartBucketAccumulator) RetainedCells() int {
	total := 0
	for _, sample := range a.seriesLast {
		total += len(sample.row)
	}
	if a.open != nil {
		total += 2 * len(a.open.scalars)
		for _, bySeries := range a.open.hists {
			for _, cell := range bySeries {
				total += len(cell.firstRow) + len(cell.lastRow)
				if cell.sumRow != nil {
					total += len(cell.sumRow)
				}
			}
		}
	}
	return total
}

// RetainedBytes 当前留存状态的字节估计（直方图行 8B/元素 + 每行 64B；detail 按 JSON 字节）。
func (a *ChartBucketAccumulator) RetainedBytes() int {
	total := 0
	for _, sample := range a.seriesLast {
		total += 64 + 8*len(sample.row)
	}
	if a.open != nil {
		total += 16 * len(a.open.scalars)
		for _, bySeries := range a.open.hists {
			for _, cell := range bySeries {
				total += (64 + 8*len(cell.firstRow)) + (64 + 8*len(cell.lastRow))
				if cell.sumRow != nil {
					total += 64 + 8*len(cell.sumRow)
				}
			}
		}
		for _, entries := range a.open.details {
			for _, entry := range entries {
				total += entry.size
			}
		}
	}
	return total
}

func (a *ChartBucketAccumulator) spec(metric string, kinds ...string) (MetricSpec, error) {
	spec, ok := a.specs[metric]
	if !ok {
		return MetricSpec{}, fmt.Errorf("unknown_metric:%s", metric)
	}
	for _, kind := range kinds {
		if spec.Kind == kind {
			return spec, nil
		}
	}
	return MetricSpec{}, fmt.Errorf("metric_kind_mismatch:%s:%s", metric, spec.Kind)
}

func (a *ChartBucketAccumulator) route(tsMS int) ([]map[string]any, *openBucket, error) {
	bucketID := a.axis.BucketID(tsMS)
	var sealedBelow *int
	if a.open != nil {
		v := a.open.bucketID
		sealedBelow = &v
	} else if a.maxSeen != nil {
		v := *a.maxSeen + 1
		sealedBelow = &v
	}
	if sealedBelow != nil && bucketID < *sealedBelow {
		return nil, nil, &ClosedBucketError{BucketID: bucketID}
	}
	var closed []map[string]any
	if a.open != nil && bucketID > a.open.bucketID {
		closed = append(closed, a.emit(a.open, false))
		a.open = nil
	}
	if a.open == nil {
		a.open = &openBucket{
			bucketID:    bucketID,
			scalars:     map[string][2]float64{},
			hists:       map[string]map[string]*histCell{},
			histOrder:   map[string][]string{},
			details:     map[string]map[string]detailEntry{},
			detailOrder: map[string][]string{},
		}
	}
	if a.maxSeen == nil || bucketID > *a.maxSeen {
		v := bucketID
		a.maxSeen = &v
	}
	return closed, a.open, nil
}

func (a *ChartBucketAccumulator) openBucketFor(bucketID int) (*openBucket, error) {
	if a.open != nil && a.open.bucketID == bucketID {
		return a.open, nil
	}
	if a.maxSeen != nil && bucketID <= *a.maxSeen {
		return nil, &ClosedBucketError{BucketID: bucketID}
	}
	return nil, fmt.Errorf("bucket_not_materialized:%d", bucketID)
}

func (a *ChartBucketAccumulator) emit(bucket *openBucket, incomplete bool) map[string]any {
	metrics := map[string]any{}
	for _, name := range a.specOrder {
		spec := a.specs[name]
		switch spec.Kind {
		case KindScalar, KindCounter:
			pair, ok := bucket.scalars[name]
			if !ok {
				metrics[name] = nil
			} else {
				metrics[name] = map[string]any{"min": pair[0], "max": pair[1]}
			}
		case KindHistogram:
			metrics[name] = a.emitHistogram(name, spec, bucket)
		default:
			entries := bucket.details[name]
			if len(entries) == 0 {
				metrics[name] = nil
			} else {
				out := map[string]any{}
				for _, identity := range bucket.detailOrder[name] {
					out[identity] = entries[identity].value
				}
				metrics[name] = out
			}
		}
	}
	return map[string]any{
		"bucket_id":    bucket.bucketID,
		"bucket_start": a.axis.BucketStart(bucket.bucketID),
		"incomplete":   incomplete,
		"metrics":      metrics,
	}
}

func (a *ChartBucketAccumulator) emitHistogram(name string, spec MetricSpec, bucket *openBucket) any {
	cells := bucket.hists[name]
	if len(cells) == 0 {
		return nil
	}
	seriesOut := map[string]any{}
	var total []float64
	order := bucket.histOrder[name]
	if len(order) == 0 {
		order = sortedHistKeys(cells)
	}
	for _, series := range order {
		if _, ok := cells[series]; !ok {
			continue
		}
		cell := cells[series]
		var row []float64
		if spec.normalizedMode() == ModeSum {
			if cell.sumRow != nil {
				row = append([]float64{}, cell.sumRow...)
			}
		} else {
			base := cell.baseline
			if base == nil && cell.lastTS > cell.firstTS {
				base = cell.firstRow
			}
			if base != nil {
				width := len(cell.lastRow)
				if len(base) < width {
					width = len(base)
				}
				row = make([]float64, 0, width)
				for i := 0; i < width; i++ {
					delta := cell.lastRow[i] - base[i]
					if delta < 0 {
						delta = 0
					}
					row = append(row, delta)
				}
			}
		}
		if row == nil {
			seriesOut[series] = nil
		} else {
			seriesOut[series] = floatSliceToAny(row)
		}
		if row != nil {
			if total == nil {
				total = append([]float64{}, row...)
			} else {
				// 对齐 Python zip 语义：结果宽度取两者较短（跨流行宽不同时截断）
				width := len(total)
				if len(row) < width {
					width = len(row)
				}
				merged := make([]float64, width)
				for i := 0; i < width; i++ {
					merged[i] = total[i] + row[i]
				}
				total = merged
			}
		}
	}
	var value any
	if total != nil {
		value = floatSliceToAny(total)
	}
	return map[string]any{"value": value, "series": seriesOut}
}

func validateRow(row []float64) ([]float64, error) {
	if len(row) == 0 {
		return nil, errors.New("histogram_row_empty")
	}
	out := make([]float64, len(row))
	for i, item := range row {
		if math.IsNaN(item) || math.IsInf(item, 0) {
			return nil, errors.New("histogram_row_element_invalid")
		}
		out[i] = item
	}
	return out, nil
}

// RowFromAny 把 JSON 数组转换为直方图行（校验语义对齐 _validate_row）。
func RowFromAny(v any) ([]float64, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("histogram_row_not_sequence")
	}
	if len(list) == 0 {
		return nil, errors.New("histogram_row_empty")
	}
	out := make([]float64, len(list))
	for i, item := range list {
		switch n := item.(type) {
		case float64:
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return nil, errors.New("histogram_row_element_invalid")
			}
			out[i] = n
		case int:
			out[i] = float64(n)
		case int64:
			out[i] = float64(n)
		default:
			return nil, errors.New("histogram_row_element_invalid")
		}
	}
	return out, nil
}

func floatSliceToAny(xs []float64) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

func sortedHistKeys(m map[string]*histCell) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func jsonByteSize(v any) (int, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return 0, err
	}
	return buf.Len() - 1, nil
}

func deepCopyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, child := range x {
			out[k] = deepCopyValue(child)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, child := range x {
			out[i] = deepCopyValue(child)
		}
		return out
	default:
		return v
	}
}
