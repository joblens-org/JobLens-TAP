package collectors

import (
	"sort"
	"time"
)

// NewIo 的 entry 键表（对齐 base.py L39-41）。
var (
	newIoTotalKeys     = []string{"rchar", "wchar", "syscr", "syscw", "rchar_speed", "wchar_speed"}
	newIoProcessKeys   = []string{"rchar", "wchar", "rchar_speed", "wchar_speed"}
	newIoJobProcessKey = []string{"source", "alive", "rchar", "wchar", "rchar_speed", "wchar_speed"}
)

// NewIoTransform 新 IO 原始统计累加器：持续追加，finalize 统一转升序
// 并对 syscr/syscw 计数器做时间差分得出 iops（对齐 base.py L102-187）。
type NewIoTransform struct{}

func (NewIoTransform) Init() map[string]any {
	return map[string]any{
		"timestamp": []any{}, "read_speed": []any{}, "write_speed": []any{},
		"read_bytes_total": []any{}, "write_bytes_total": []any{},
		"raw_syscr": []any{}, "raw_syscw": []any{},
		"fileIO": map[string]any{}, "fileMeta": map[string]any{}, "processes": map[string]any{},
	}
}

func (NewIoTransform) Accumulate(acc map[string]any, t string, data, _ map[string]any) {
	total, _ := data["job_total"].(map[string]any)
	appendAny(acc, "timestamp", t)
	for key, src := range map[string]string{
		"read_speed": "rchar_speed", "write_speed": "wchar_speed",
		"read_bytes_total": "rchar", "write_bytes_total": "wchar",
		"raw_syscr": "syscr", "raw_syscw": "syscw",
	} {
		appendOr(acc, key, total, src, 0)
	}

	fileIO := acc["fileIO"].(map[string]any)
	fileMeta := acc["fileMeta"].(map[string]any)
	files, _ := data["files"].([]any)
	for _, f := range files {
		fd, ok := f.(map[string]any)
		if !ok {
			continue
		}
		path, _ := fd["path"].(string)
		if path == "" {
			continue // 对齐 base.py L124-125
		}
		// fileMeta 每轮整体覆盖，pos 映射为 size（对齐 base.py L126-130）
		fileMeta[path] = map[string]any{
			"mount_point": strOr(fd, "mount_point", ""),
			"fs_type":     strOr(fd, "fs_type", ""),
			"size":        numOrAny(fd, "pos", 0),
		}
		pathEntry, ok := fileIO[path].(map[string]any)
		if !ok {
			pathEntry = map[string]any{}
			fileIO[path] = pathEntry
		}
		if _, ok := pathEntry["_total"]; !ok {
			pathEntry["_total"] = newEntry(newIoTotalKeys)
		}
		totalEntry := pathEntry["_total"].(map[string]any)
		appendAny(totalEntry, "timestamp", t)
		fileTotal, _ := fd["total"].(map[string]any)
		for _, k := range newIoTotalKeys {
			appendOr(totalEntry, k, fileTotal, k, 0)
		}
		appendPidSeries(pathEntry, newIoProcessKeys, t, fd["processes"])
	}

	appendPidSeries(acc["processes"].(map[string]any), newIoJobProcessKey, t, data["processes"])
}

func (NewIoTransform) Finalize(acc map[string]any) map[string]any {
	// 对齐 base.py L162-167：先反转再计算 iops（iops 基于升序数据差分）
	for _, key := range []string{
		"timestamp", "read_speed", "write_speed", "read_bytes_total",
		"write_bytes_total", "raw_syscr", "raw_syscw",
	} {
		reverseAny(acc[key].([]any))
	}
	fileIO := acc["fileIO"].(map[string]any)
	for _, pe := range fileIO {
		for _, entry := range pe.(map[string]any) {
			reverseEntryLists(entry.(map[string]any))
		}
	}
	for _, entry := range acc["processes"].(map[string]any) {
		reverseEntryLists(entry.(map[string]any))
	}

	paths := make([]string, 0, len(fileIO))
	for p := range fileIO {
		paths = append(paths, p)
	}
	sort.Strings(paths) // 对齐 base.py L182 sorted

	timestamps := make([]string, 0)
	for _, ts := range acc["timestamp"].([]any) {
		timestamps = append(timestamps, ts.(string))
	}
	return map[string]any{
		"timestamp": acc["timestamp"],
		"value": map[string]any{
			"read_speed":        acc["read_speed"],
			"write_speed":       acc["write_speed"],
			"read_bytes_total":  acc["read_bytes_total"],
			"write_bytes_total": acc["write_bytes_total"],
			"read_iops":         toAnyList(iopsFromCounters(timestamps, toFloats(acc["raw_syscr"].([]any)))),
			"write_iops":        toAnyList(iopsFromCounters(timestamps, toFloats(acc["raw_syscw"].([]any)))),
			"paths":             toAnyList(paths),
			"fileIO":            fileIO,
			"fileMeta":          acc["fileMeta"],
			"processes":         acc["processes"],
		},
	}
}

// newEntry 创建 {timestamp: []} + keys 各空列表的序列骨架。
func newEntry(keys []string) map[string]any {
	entry := map[string]any{"timestamp": []any{}}
	for _, k := range keys {
		entry[k] = []any{}
	}
	return entry
}

// appendPidSeries 把 processes[] 按 str(pid) 分组追加到 parent（对齐 base.py L140-149/151-160）。
func appendPidSeries(parent map[string]any, keys []string, t string, procs any) {
	list, _ := procs.([]any)
	for _, p := range list {
		proc, ok := p.(map[string]any)
		if !ok {
			continue
		}
		pid := pythonStr(numOrAny(proc, "pid", ""))
		if pid == "" {
			continue // 对齐 base.py L142-143
		}
		entry, ok := parent[pid].(map[string]any)
		if !ok {
			entry = newEntry(keys)
			parent[pid] = entry
		}
		appendAny(entry, "timestamp", t)
		for _, k := range keys {
			appendOr(entry, k, proc, k, 0)
		}
	}
}

// numOrAny 原样读取 m[key]，缺失时返回 def（对齐 dict.get 透传）。
func numOrAny(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

func toFloats(list []any) []float64 {
	out := make([]float64, 0, len(list))
	for _, v := range list {
		f, _ := toFloat(v)
		out = append(out, f)
	}
	return out
}

// toAnyList 把具体类型切片转为 []any，保持 value 内序列容器类型统一。
func toAnyList[T any](xs []T) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// iopsFromCounters 对累计计数器做相邻差分（对齐 base.py L285-296）：
// 首点固定 0；时间解析失败、elapsed<=0 或 delta<0 均为 0。
func iopsFromCounters(timestamps []string, counters []float64) []float64 {
	iops := []float64{0.0}
	for i := 1; i < len(counters); i++ {
		prev := parseISOTimestamp(timestamps[i-1])
		cur := parseISOTimestamp(timestamps[i])
		if prev.IsZero() || cur.IsZero() {
			iops = append(iops, 0.0)
			continue
		}
		elapsed := cur.Sub(prev).Seconds()
		delta := counters[i] - counters[i-1]
		if elapsed > 0 && delta >= 0 {
			iops = append(iops, delta/elapsed)
		} else {
			iops = append(iops, 0.0)
		}
	}
	return iops
}

// parseISOTimestamp 解析 ISO 时间戳，失败返回零值
// （对齐 base.py L299-303 的 fromisoformat + Z 后缀替换；真实数据为 RFC3339）。
func parseISOTimestamp(ts string) time.Time {
	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

// registerNewIO 对齐 collectors/new_io_usage.py。
func registerNewIO() {
	register(CollectorDef{
		ID:      "new_io_usage",
		Trigger: "new_io_usage_collector",
		Metric:  "io_read_speed,io_write_speed",
		Section: "fileio",
		Outputs: []OutputDef{
			{Key: "job_io", Name: "File IO", Unit: "bytes_per_sec", Chart: "line", Fields: []string{
				"job_total.rchar", "job_total.wchar", "job_total.syscr", "job_total.syscw",
				"job_total.rchar_speed", "job_total.wchar_speed",
				"files.path", "files.mount_point", "files.fs_type", "files.pos",
				"files.total.rchar", "files.total.wchar", "files.total.syscr", "files.total.syscw",
				"files.total.rchar_speed", "files.total.wchar_speed",
				"files.processes.pid", "files.processes.rchar", "files.processes.wchar",
				"files.processes.rchar_speed", "files.processes.wchar_speed",
				"processes.pid", "processes.source", "processes.alive",
				"processes.rchar", "processes.wchar", "processes.rchar_speed", "processes.wchar_speed",
			}},
			{Key: "job_io_latency", Name: "IO Latency Distribution", Unit: "count", Chart: "line", Fields: []string{
				"job_latency.read_hist", "job_latency.write_hist",
			}},
		},
		Transforms: map[string]Transform{
			"job_io":         NewIoTransform{},
			"job_io_latency": IoLatencyTransform{},
		},
	})
}
