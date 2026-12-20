package collectors

// 数值用例全部对照 legacy/backend/collectors/base.py 的算法逐字段推导，预期值来源见各注释。
//
// 注：task-3-brief.md Step 3.1 的三个测试断言的输出结构（平铺标量/points 列表）
// 与其自声明的移植源 base.py 的 Finalize 返回结构（{"timestamp": [...], "value": ...}）
// 冲突；本文件保留三个测试的行为意图（scale/升序/求和），断言修正为 base.py 语义。
// 决策依据：brief 第 7 行与任务 CONTEXT 均指定 base.py 为移植权威源。

import (
	"math"
	"testing"
)

// almostEqual 浮点比较，1e-9 容差（任务要求）。
func almostEqual(a, b float64) bool { return math.Abs(a-b) <= 1e-9 }

// num 把 any 数值转为 float64 便于容差比较。
func num(t *testing.T, v any) float64 {
	t.Helper()
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		t.Fatalf("非数值: %#v", v)
		return 0
	}
}

// anyList 断言 v 是 []any 并返回。
func anyList(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("不是 []any: %#v", v)
	}
	return s
}

func anyMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("不是 map[string]any: %#v", v)
	}
	return m
}

// ---------- Direct（base.py L54-73）----------

// TestDirectTransformScale 是 brief 用例 1：单点 cpuPercent=12.5，scale=1。
// 预期 base.py L68：value = 12.5 * 1 = 12.5；timestamp 保留原值（单点 reverse 不变）。
func TestDirectTransformScale(t *testing.T) {
	tr := DirectTransform{Source: "cpuPercent", Scale: 1}
	acc := tr.Init()
	tr.Accumulate(acc, "2026-09-17T10:00:00+08:00", nil, map[string]any{"cpuPercent": 12.5})
	got := tr.Finalize(acc)
	vals := anyList(t, got["value"])
	if len(vals) != 1 || !almostEqual(num(t, vals[0]), 12.5) {
		t.Fatalf("value=%v", got["value"])
	}
	ts := anyList(t, got["timestamp"])
	if len(ts) != 1 || ts[0] != "2026-09-17T10:00:00+08:00" {
		t.Fatalf("timestamp=%v", got["timestamp"])
	}
}

// TestDirectTransformSemantics 覆盖 scale=1024（cpumem.py job_mem）、
// source 取末段字段名、显式 nil 保留、字段缺失补 0、降序输入转升序。
func TestDirectTransformSemantics(t *testing.T) {
	tr := DirectTransform{Source: "summary.mem_rss_kb", Scale: 1024}
	acc := tr.Init()
	// 降序输入（TAP raw records 时间降序）：
	// t2 缺字段 → 0*1024=0（base.py L67 get 缺省 0）；t1 值 100 → 102400
	tr.Accumulate(acc, "t2", nil, map[string]any{})
	tr.Accumulate(acc, "t1", nil, map[string]any{"mem_rss_kb": 100})
	got := tr.Finalize(acc)
	// finalize reverse（base.py L71-72）后转升序
	vals := anyList(t, got["value"])
	if len(vals) != 2 || !almostEqual(num(t, vals[0]), 102400) || !almostEqual(num(t, vals[1]), 0) {
		t.Fatalf("value=%v", vals)
	}
	ts := anyList(t, got["timestamp"])
	if ts[0] != "t1" || ts[1] != "t2" {
		t.Fatalf("timestamp=%v", ts)
	}

	// 显式 nil → 保留 nil（base.py L68 `if value is not None else None`）
	acc2 := tr.Init()
	tr.Accumulate(acc2, "t1", nil, map[string]any{"mem_rss_kb": nil})
	got2 := tr.Finalize(acc2)
	vals2 := anyList(t, got2["value"])
	if len(vals2) != 1 || vals2[0] != nil {
		t.Fatalf("nil 语义: %#v", vals2)
	}
}

// ---------- SumConnections（base.py L76-99）----------

// TestSumConnectionsTransform 是 brief 用例 3：
// 两连接 send_rate 1.5+0.5=2.0、recv_rate 2.5+1.0=3.5（base.py L91 逐字段求和）。
func TestSumConnectionsTransform(t *testing.T) {
	tr := SumConnectionsTransform{Fields: []string{"send_rate", "recv_rate"}}
	acc := tr.Init()
	summary := map[string]any{"connections": []any{
		map[string]any{"send_rate": 1.5, "recv_rate": 2.5},
		map[string]any{"send_rate": 0.5, "recv_rate": 1.0},
	}}
	tr.Accumulate(acc, "t1", nil, summary)
	out := tr.Finalize(acc)
	value := anyMap(t, out["value"])
	send := anyList(t, value["send_rate"])
	recv := anyList(t, value["recv_rate"])
	if !almostEqual(num(t, send[0]), 2.0) || !almostEqual(num(t, recv[0]), 3.5) {
		t.Fatalf("out=%v", out)
	}
}

// TestSumConnectionsMultiPoints 覆盖多时间点降序→升序、connections 缺失/空 → 0、
// 连接缺字段按 0 计（base.py L87-91 get 缺省 0）。
func TestSumConnectionsMultiPoints(t *testing.T) {
	tr := SumConnectionsTransform{Fields: []string{"send_rate"}}
	acc := tr.Init()
	tr.Accumulate(acc, "t3", nil, nil)                                    // 无 summary → 0
	tr.Accumulate(acc, "t2", nil, map[string]any{"connections": []any{}}) // 空列表 → 0
	tr.Accumulate(acc, "t1", nil, map[string]any{"connections": []any{
		map[string]any{"send_rate": 2},
		map[string]any{"other": 9}, // 缺 send_rate → 0
	}})
	out := tr.Finalize(acc)
	ts := anyList(t, out["timestamp"])
	if ts[0] != "t1" || ts[1] != "t2" || ts[2] != "t3" {
		t.Fatalf("timestamp=%v", ts)
	}
	send := anyList(t, anyMap(t, out["value"])["send_rate"])
	if len(send) != 3 || !almostEqual(num(t, send[0]), 2) || !almostEqual(num(t, send[1]), 0) || !almostEqual(num(t, send[2]), 0) {
		t.Fatalf("send_rate=%v", send)
	}
}

// ---------- NewIo（base.py L102-187）----------

// TestNewIoTransformAscendingAndTotals 是 brief 用例 2：
// 降序输入 t2/t1，finalize reverse 后 timestamp 与 totals 均升序（base.py L162-167）。
// 时间非法（"t1"）时 iops 全 0（base.py L285-296 解析失败 → 0.0）。
func TestNewIoTransformAscendingAndTotals(t *testing.T) {
	tr := NewIoTransform{}
	acc := tr.Init()
	tr.Accumulate(acc, "t2", map[string]any{"job_total": map[string]any{"rchar": 200, "wchar": 20}}, nil)
	tr.Accumulate(acc, "t1", map[string]any{"job_total": map[string]any{"rchar": 100, "wchar": 10}}, nil)
	out := tr.Finalize(acc)
	ts := anyList(t, out["timestamp"])
	if len(ts) != 2 || ts[0] != "t1" || ts[1] != "t2" {
		t.Fatalf("not ascending: %v", ts)
	}
	value := anyMap(t, out["value"])
	if got := anyList(t, value["read_bytes_total"]); !almostEqual(num(t, got[0]), 100) || !almostEqual(num(t, got[1]), 200) {
		t.Fatalf("read_bytes_total=%v", got)
	}
	if got := anyList(t, value["write_bytes_total"]); !almostEqual(num(t, got[0]), 10) || !almostEqual(num(t, got[1]), 20) {
		t.Fatalf("write_bytes_total=%v", got)
	}
	// 非法时间戳 → iops [0,0]
	riops := anyList(t, value["read_iops"])
	if len(riops) != 2 || !almostEqual(num(t, riops[0]), 0) || !almostEqual(num(t, riops[1]), 0) {
		t.Fatalf("read_iops=%v", riops)
	}
}

// TestNewIoTransformFullStructure 覆盖 files/fileIO(_total+pid)/fileMeta(pos→size)/
// job processes(source/alive 透传)/paths 排序/合法时间戳 iops 差分。
func TestNewIoTransformFullStructure(t *testing.T) {
	tr := NewIoTransform{}
	acc := tr.Init()
	// t2（后采集，降序输入在前）
	tr.Accumulate(acc, "2026-09-17T10:00:02Z", map[string]any{
		"job_total": map[string]any{"rchar": 200, "syscr": 150, "rchar_speed": 50},
		"files": []any{
			map[string]any{ // path 为空 → 跳过（base.py L124-125）
				"path": "", "total": map[string]any{"rchar": 1},
			},
			map[string]any{
				"path": "/a", "mount_point": "/mp1", "fs_type": "xfs", "pos": 12,
				"total":     map[string]any{"rchar": 200, "syscr": 150},
				"processes": []any{map[string]any{"pid": 7, "rchar": 20, "rchar_speed": 5}},
			},
			map[string]any{
				"path": "/b", "mount_point": "/mp2", "fs_type": "ext4", "pos": 22,
				"total":     map[string]any{"rchar": 200, "syscr": 150},
				"processes": []any{map[string]any{"pid": 7, "rchar": 20, "rchar_speed": 5}},
			},
		},
		"processes": []any{map[string]any{
			"pid": 1, "source": "proc", "alive": true, "rchar": 200, "rchar_speed": 50,
		}},
	}, nil)
	// t1（先采集）
	tr.Accumulate(acc, "2026-09-17T10:00:00Z", map[string]any{
		"job_total": map[string]any{"rchar": 100, "syscr": 100, "rchar_speed": 25},
		"files": []any{
			map[string]any{
				"path": "/a", "mount_point": "/mp1", "fs_type": "xfs", "pos": 11,
				"total":     map[string]any{"rchar": 100, "syscr": 100},
				"processes": []any{map[string]any{"pid": 7, "rchar": 10, "rchar_speed": 2.5}},
			},
			map[string]any{
				"path": "/b", "mount_point": "/mp2b", "fs_type": "ext4b", "pos": 21,
				"total":     map[string]any{"rchar": 100, "syscr": 100},
				"processes": []any{map[string]any{"pid": 7, "rchar": 10, "rchar_speed": 2.5}},
			},
		},
		"processes": []any{map[string]any{
			"pid": 1, "source": "proc", "alive": false, "rchar": 100, "rchar_speed": 25,
		}},
	}, nil)
	out := tr.Finalize(acc)
	value := anyMap(t, out["value"])

	// iops：finalize 先 reverse 再差分（base.py L162-167 后 L180-181），
	// 升序后 syscr=[100,150]，间隔 2s → read_iops=[0,25]；syscw 缺失 [0,100]→delta 0 → [0,0]
	if got := anyList(t, value["read_iops"]); !almostEqual(num(t, got[0]), 0) || !almostEqual(num(t, got[1]), 25) {
		t.Fatalf("read_iops=%v", got)
	}
	// paths 排序（base.py L182 sorted）
	if got := anyList(t, value["paths"]); got[0] != "/a" || got[1] != "/b" {
		t.Fatalf("paths=%v", got)
	}
	// fileIO["/a"]["_total"]：6 键 + timestamp，升序
	fa := anyMap(t, anyMap(t, value["fileIO"])["/a"])
	faTotal := anyMap(t, fa["_total"])
	if got := anyList(t, faTotal["rchar"]); !almostEqual(num(t, got[0]), 100) || !almostEqual(num(t, got[1]), 200) {
		t.Fatalf("fileIO /a _total rchar=%v", got)
	}
	if got := anyList(t, faTotal["syscr"]); !almostEqual(num(t, got[0]), 100) || !almostEqual(num(t, got[1]), 150) {
		t.Fatalf("fileIO /a _total syscr=%v", got)
	}
	if got := anyList(t, faTotal["timestamp"]); got[0] != "2026-09-17T10:00:00Z" {
		t.Fatalf("fileIO /a _total timestamp=%v", got)
	}
	// 缺失键补 0（base.py L139 get 缺省 0）：wchar_speed 未提供 → [0,0]
	if got := anyList(t, faTotal["wchar_speed"]); !almostEqual(num(t, got[0]), 0) || !almostEqual(num(t, got[1]), 0) {
		t.Fatalf("fileIO /a _total wchar_speed=%v", got)
	}
	// fileIO["/a"]["7"]：进程级 4 键（无 syscr）
	fa7 := anyMap(t, fa["7"])
	if _, has := fa7["syscr"]; has {
		t.Fatalf("进程级不应有 syscr: %#v", fa7)
	}
	if got := anyList(t, fa7["rchar"]); !almostEqual(num(t, got[0]), 10) || !almostEqual(num(t, got[1]), 20) {
		t.Fatalf("fileIO /a 7 rchar=%v", got)
	}
	// fileMeta：每轮覆盖（base.py L126-130 直接赋值）→ 最终为最后一轮（t1）的值；pos→size
	fm := anyMap(t, value["fileMeta"])
	if got := anyMap(t, fm["/b"]); num(t, got["size"]) != 21 || got["mount_point"] != "/mp2b" {
		t.Fatalf("fileMeta /b=%v", got)
	}
	// job processes：source/alive 原样透传（base.py L159-160 所有键逐点 append），rchar 升序
	p1 := anyMap(t, anyMap(t, value["processes"])["1"])
	if got := anyList(t, p1["source"]); got[0] != "proc" || got[1] != "proc" {
		t.Fatalf("processes 1 source=%v", got)
	}
	if got := anyList(t, p1["alive"]); got[0] != false || got[1] != true {
		t.Fatalf("processes 1 alive=%v", got)
	}
	if got := anyList(t, p1["rchar"]); !almostEqual(num(t, got[0]), 100) || !almostEqual(num(t, got[1]), 200) {
		t.Fatalf("processes 1 rchar=%v", got)
	}
	// 顶层速度序列：rchar_speed 升序 [25,50]
	if got := anyList(t, value["read_speed"]); !almostEqual(num(t, got[0]), 25) || !almostEqual(num(t, got[1]), 50) {
		t.Fatalf("read_speed=%v", got)
	}
}

// ---------- IoLatency（base.py L190-209）----------

// TestIoLatencyTransform：直方图逐点拷贝透传，降序→升序；缺 job_latency → 空列表。
func TestIoLatencyTransform(t *testing.T) {
	tr := IoLatencyTransform{}
	acc := tr.Init()
	tr.Accumulate(acc, "t2", map[string]any{"job_latency": map[string]any{
		"read_hist":  []any{float64(3), float64(4)},
		"write_hist": []any{float64(9)},
	}}, nil)
	tr.Accumulate(acc, "t1", map[string]any{"job_latency": map[string]any{
		"read_hist": []any{float64(1), float64(2)},
	}}, nil)
	tr.Accumulate(acc, "t0", nil, nil) // 缺 job_latency → [[], ...]（get 缺省 []）
	out := tr.Finalize(acc)
	ts := anyList(t, out["timestamp"])
	if ts[0] != "t0" || ts[1] != "t1" || ts[2] != "t2" {
		t.Fatalf("timestamp=%v", ts)
	}
	value := anyMap(t, out["value"])
	rh := anyList(t, value["read_hist"])
	if len(rh) != 3 || len(anyList(t, rh[0])) != 0 || num(t, anyList(t, rh[1])[0]) != 1 || num(t, anyList(t, rh[2])[1]) != 4 {
		t.Fatalf("read_hist=%v", rh)
	}
	wh := anyList(t, value["write_hist"])
	if len(anyList(t, wh[1])) != 0 || num(t, anyList(t, wh[2])[0]) != 9 {
		t.Fatalf("write_hist=%v", wh)
	}
}

// ---------- FsMeta（base.py L212-276）----------

// TestFsMetaTransform 覆盖：按 op_name 分组、avg/max_latency_us 换算、
// latency_hist 仅在记录带该键时追加、processes.errors 求和、全序列升序。
func TestFsMetaTransform(t *testing.T) {
	tr := FsMetaTransform{}
	acc := tr.Init()
	// t2（降序输入在前）
	tr.Accumulate(acc, "t2", map[string]any{
		"job_metadata_ops_total": 10,
		"job_metadata_ops_rate":  5,
		"job_ops": []any{
			map[string]any{ // op_name 为空 → 跳过（base.py L227-228）
				"op_name": "", "calls": 99,
			},
			map[string]any{ // t2 的 stat 不带 latency_hist → 不追加
				"op_name": "stat", "calls": 2, "calls_rate": 2, "errors": 1, "success": 1,
				"last_errno": 0, "total_latency_ns": 1000, "max_latency_ns": 2000,
			},
			map[string]any{
				"op_name": "open", "calls": 1, "total_latency_ns": 500, "max_latency_ns": 500,
			},
		},
		"processes": []any{map[string]any{
			"pid": 1, "metadata_ops_total": 3, "metadata_ops_rate": 1.5,
			"ops": []any{map[string]any{"errors": 1}, map[string]any{"errors": 2}},
		}},
	}, nil)
	// t1
	tr.Accumulate(acc, "t1", map[string]any{
		"job_metadata_ops_total": 4,
		"job_metadata_ops_rate":  2,
		"job_ops": []any{
			map[string]any{ // t1 的 stat 带 latency_hist → 追加一次
				"op_name": "stat", "calls": 3, "calls_rate": 3, "errors": 0, "success": 3,
				"last_errno": 0, "total_latency_ns": 3000, "max_latency_ns": 5000,
				"latency_hist": []any{float64(1), float64(2)},
			},
		},
		"processes": []any{map[string]any{
			"pid": 1, "metadata_ops_total": 1, "metadata_ops_rate": 0.5,
			"ops": []any{map[string]any{"errors": 4}},
		}},
	}, nil)
	out := tr.Finalize(acc)
	// 顶层升序
	if got := anyList(t, out["timestamp"]); got[0] != "t1" || got[1] != "t2" {
		t.Fatalf("timestamp=%v", got)
	}
	value := anyMap(t, out["value"])
	if got := anyList(t, value["ops_total"]); !almostEqual(num(t, got[0]), 4) || !almostEqual(num(t, got[1]), 10) {
		t.Fatalf("ops_total=%v", got)
	}
	if got := anyList(t, value["ops_rate"]); !almostEqual(num(t, got[0]), 2) || !almostEqual(num(t, got[1]), 5) {
		t.Fatalf("ops_rate=%v", got)
	}
	// ops 分组：stat 升序 [t1, t2]
	ops := anyMap(t, value["ops"])
	stat := anyMap(t, ops["stat"])
	// avg_latency_us：t1 = 3000ns/3/1000 = 1.0；t2 = 1000/2/1000 = 0.5（base.py L238）
	if got := anyList(t, stat["avg_latency_us"]); !almostEqual(num(t, got[0]), 1.0) || !almostEqual(num(t, got[1]), 0.5) {
		t.Fatalf("stat avg_latency_us=%v", got)
	}
	// max_latency_us：t1 = 5000/1000 = 5.0；t2 = 2.0（base.py L239）
	if got := anyList(t, stat["max_latency_us"]); !almostEqual(num(t, got[0]), 5.0) || !almostEqual(num(t, got[1]), 2.0) {
		t.Fatalf("stat max_latency_us=%v", got)
	}
	if got := anyList(t, stat["calls"]); !almostEqual(num(t, got[0]), 3) || !almostEqual(num(t, got[1]), 2) {
		t.Fatalf("stat calls=%v", got)
	}
	// calls=0 时 avg=0（base.py L238 `if calls else 0`）：构造单点 acc 验证
	accZero := tr.Init()
	tr.Accumulate(accZero, "t1", map[string]any{
		"job_ops": []any{map[string]any{"op_name": "stat", "total_latency_ns": 999}},
	}, nil)
	zeroOut := anyMap(t, tr.Finalize(accZero)["value"])
	if got := anyList(t, anyMap(t, anyMap(t, zeroOut["ops"])["stat"])["avg_latency_us"]); !almostEqual(num(t, got[0]), 0) {
		t.Fatalf("calls=0 avg=%v", got)
	}
	// latency_hist：仅 t1 带 → 长度 1，值为拷贝
	lh := anyMap(t, value["latency_hist"])
	if got := anyList(t, lh["stat"]); len(got) != 1 || num(t, anyList(t, got[0])[0]) != 1 {
		t.Fatalf("latency_hist=%v", got)
	}
	// 第二个操作 open 也在分组里
	if _, has := ops["open"]; !has {
		t.Fatalf("ops 缺 open: %#v", ops)
	}
	// processes：errors = 1+2 与 4 求和（base.py L255），升序 [t1=4, t2=3]
	p1 := anyMap(t, anyMap(t, value["processes"])["1"])
	if got := anyList(t, p1["errors"]); !almostEqual(num(t, got[0]), 4) || !almostEqual(num(t, got[1]), 3) {
		t.Fatalf("processes errors=%v", got)
	}
	if got := anyList(t, p1["ops_rate"]); !almostEqual(num(t, got[0]), 0.5) || !almostEqual(num(t, got[1]), 1.5) {
		t.Fatalf("processes ops_rate=%v", got)
	}
}

// ---------- GpuSummary（base.py L306-362）----------

// TestGpuSummaryTransformNil：无任何时间点时 Finalize 返回 nil（base.py L340-342，必须保留）。
func TestGpuSummaryTransformNil(t *testing.T) {
	tr := GpuSummaryTransform{}
	acc := tr.Init()
	if out := tr.Finalize(acc); out != nil {
		t.Fatalf("期望 nil，得到 %#v", out)
	}
}

// TestGpuSummaryTransform 覆盖：summary 标量、gpu_count 首值锁定、
// devices 按 GPU{index} 分组、5 个设备列表键、序列升序。
func TestGpuSummaryTransform(t *testing.T) {
	tr := GpuSummaryTransform{}
	acc := tr.Init()
	dev := func(idx, util int) map[string]any {
		return map[string]any{
			"gpu_index": idx, "gpu_name": "A100", "gpu_mem_total_bytes": 8000, "process_type": "M",
			"gpu_util": util, "sm_util": util + 1, "mem_bw_util": util + 2,
			"mem_used_bytes": util + 3, "gpu_mem_bw_util": util + 4,
		}
	}
	// t2（降序输入在前）；gpu_count=9 不应覆盖首值 2（base.py L318-321 只在 None 时赋值）
	tr.Accumulate(acc, "t2", nil, map[string]any{
		"gpu_count": 2, "total_gpu_mem_bytes": 1000,
		"avg_gpu_util": 60, "avg_sm_util": 61, "avg_mem_bw_util": 62,
		"avg_gpu_mem_bw_util": 63, "total_mem_used_bytes": 64,
		"devices": []any{dev(0, 11), dev(1, 21)},
	})
	tr.Accumulate(acc, "t1", nil, map[string]any{
		"gpu_count": 9, "total_gpu_mem_bytes": 9000,
		"avg_gpu_util": 50, "avg_sm_util": 51, "avg_mem_bw_util": 52,
		"avg_gpu_mem_bw_util": 53, "total_mem_used_bytes": 54,
		"devices": []any{dev(0, 1)},
	})
	out := tr.Finalize(acc)
	// timestamp 升序（注意 init 存储 "timestamps" 复数、输出 "timestamp" 单数）
	if got := anyList(t, out["timestamp"]); got[0] != "t1" || got[1] != "t2" {
		t.Fatalf("timestamp=%v", got)
	}
	summary := anyMap(t, out["summary"])
	if num(t, summary["gpu_count"]) != 2 || num(t, summary["total_gpu_mem_bytes"]) != 1000 {
		t.Fatalf("summary 锁定失败: %v", summary)
	}
	if got := anyList(t, summary["avg_gpu_util"]); !almostEqual(num(t, got[0]), 50) || !almostEqual(num(t, got[1]), 60) {
		t.Fatalf("avg_gpu_util=%v", got)
	}
	devices := anyMap(t, out["devices"])
	if len(devices) != 2 {
		t.Fatalf("devices=%v", devices)
	}
	g0 := anyMap(t, devices["GPU0"])
	if got := anyList(t, g0["gpu_util"]); !almostEqual(num(t, got[0]), 1) || !almostEqual(num(t, got[1]), 11) {
		t.Fatalf("GPU0 gpu_util=%v", got)
	}
	if got := anyList(t, g0["mem_used_bytes"]); !almostEqual(num(t, got[0]), 4) || !almostEqual(num(t, got[1]), 14) {
		t.Fatalf("GPU0 mem_used_bytes=%v", got)
	}
	if g0["gpu_name"] != "A100" || num(t, g0["gpu_mem_total_bytes"]) != 8000 || g0["process_type"] != "M" {
		t.Fatalf("GPU0 固定字段: %#v", g0)
	}
	g1 := anyMap(t, devices["GPU1"])
	if got := anyList(t, g1["gpu_util"]); len(got) != 1 || !almostEqual(num(t, got[0]), 21) {
		t.Fatalf("GPU1 gpu_util=%v", got)
	}
}

// ---------- Registry（brief Step 3.3 + registry.py + detail_fields.py）----------

// TestRegistry 断言 5 个 collector 注册齐全、section 归属与 outputs/fields
// 对齐 registry.py 与 detail_fields.py 的 FIELDS 表。
func TestRegistry(t *testing.T) {
	wantSection := map[string]string{
		"cpumem": "resources", "net": "network", "gpu": "gpu",
		"new_io_usage": "fileio", "fs_metadata": "fsmetadata",
	}
	if len(Registry) != len(wantSection) {
		t.Fatalf("Registry 数量=%d: %v", len(Registry), Registry)
	}
	for id, section := range wantSection {
		def, ok := Registry[id]
		if !ok {
			t.Fatalf("缺 collector %s", id)
		}
		if def.Section != section {
			t.Fatalf("%s section=%s 期望 %s", id, def.Section, section)
		}
		if len(def.Outputs) == 0 || len(def.Transforms) != len(def.Outputs) {
			t.Fatalf("%s outputs/transforms 不配套: %#v", id, def)
		}
		for _, o := range def.Outputs {
			if _, ok := def.Transforms[o.Key]; !ok {
				t.Fatalf("%s 缺 %s 的 transform", id, o.Key)
			}
		}
	}
	// outputs 的 key 与 fields 对齐 detail_fields.py FIELDS
	fieldsOf := func(id, key string) []string {
		t.Helper()
		for _, o := range Registry[id].Outputs {
			if o.Key == key {
				return o.Fields
			}
		}
		t.Fatalf("%s 无 output %s", id, key)
		return nil
	}
	if got := fieldsOf("cpumem", "job_cpu"); len(got) != 1 || got[0] != "summary.cpuPercent" {
		t.Fatalf("job_cpu fields=%v", got)
	}
	if got := fieldsOf("cpumem", "job_mem"); len(got) != 1 || got[0] != "summary.mem_rss_kb" {
		t.Fatalf("job_mem fields=%v", got)
	}
	if got := fieldsOf("net", "job_net"); len(got) != 2 {
		t.Fatalf("job_net fields=%v", got)
	}
	if got := fieldsOf("gpu", "job_gpu"); len(got) != 16 {
		t.Fatalf("job_gpu fields=%v", got)
	}
	if got := fieldsOf("new_io_usage", "job_io"); len(got) != 28 {
		t.Fatalf("job_io fields=%d %v", len(got), got)
	}
	if got := fieldsOf("new_io_usage", "job_io_latency"); len(got) != 2 {
		t.Fatalf("job_io_latency fields=%v", got)
	}
	if got := fieldsOf("fs_metadata", "job_fsmeta"); len(got) != 15 {
		t.Fatalf("job_fsmeta fields=%d %v", len(got), got)
	}
	// transform 参数语义：job_mem 的 scale=1024（cpumem.py L21）
	memTr, ok := Registry["cpumem"].Transforms["job_mem"].(DirectTransform)
	if !ok || !almostEqual(memTr.Scale, 1024) {
		t.Fatalf("job_mem transform=%#v", memTr)
	}
	netTr, ok := Registry["net"].Transforms["job_net"].(SumConnectionsTransform)
	if !ok || len(netTr.Fields) != 2 || netTr.Fields[0] != "send_rate" {
		t.Fatalf("job_net transform=%#v", netTr)
	}
	if _, ok := Registry["gpu"].Transforms["job_gpu"].(GpuSummaryTransform); !ok {
		t.Fatal("job_gpu 应为 GpuSummaryTransform")
	}
	if _, ok := Registry["new_io_usage"].Transforms["job_io"].(NewIoTransform); !ok {
		t.Fatal("job_io 应为 NewIoTransform")
	}
	if _, ok := Registry["new_io_usage"].Transforms["job_io_latency"].(IoLatencyTransform); !ok {
		t.Fatal("job_io_latency 应为 IoLatencyTransform")
	}
	if _, ok := Registry["fs_metadata"].Transforms["job_fsmeta"].(FsMetaTransform); !ok {
		t.Fatal("job_fsmeta 应为 FsMetaTransform")
	}
}

// TestRegistryMetadataMatchesLegacy 校验各采集器 trigger/metric 与 output 的
// name/unit/chart 逐字等于 legacy 插件类声明（基准：legacy/backend/collectors/
// {cpumem,net,gpu,new_io_usage,fsmetadata}.py 的 outputs = [...] 条目）。
func TestRegistryMetadataMatchesLegacy(t *testing.T) {
	type outputMeta struct {
		key, name, unit, chart string
	}
	want := []struct {
		id, trigger, metric string
		outputs             []outputMeta
	}{
		{
			id: "cpumem", trigger: "cpumem_collector", metric: "cpu,mem",
			outputs: []outputMeta{
				{"job_cpu", "CPU Usage", "percent", "line"},
				{"job_mem", "Memory Usage", "bytes", "line"},
			},
		},
		{
			id: "net", trigger: "net_collector", metric: "net",
			outputs: []outputMeta{
				{"job_net", "Network Speed", "bytes_per_sec", "line"},
			},
		},
		{
			id: "gpu", trigger: "gpu_collector", metric: "gpu",
			outputs: []outputMeta{
				{"job_gpu", "GPU Monitoring", "percent", "line"},
			},
		},
		{
			id: "new_io_usage", trigger: "new_io_usage_collector", metric: "io_read_speed,io_write_speed",
			outputs: []outputMeta{
				{"job_io", "File IO", "bytes_per_sec", "line"},
				{"job_io_latency", "IO Latency Distribution", "count", "line"},
			},
		},
		{
			id: "fs_metadata", trigger: "fs_metadata_collector", metric: "fsmeta_ops_rate",
			outputs: []outputMeta{
				{"job_fsmeta", "Filesystem Metadata Operations", "count", "line"},
			},
		},
	}
	if len(want) != len(PluginOrder) {
		t.Fatalf("用例数=%d 与 PluginOrder=%d 不一致", len(want), len(PluginOrder))
	}
	for i, w := range want {
		if PluginOrder[i] != w.id {
			t.Fatalf("PluginOrder[%d]=%s 期望 %s", i, PluginOrder[i], w.id)
		}
		def, ok := Registry[w.id]
		if !ok {
			t.Fatalf("缺 collector %s", w.id)
		}
		if def.Trigger != w.trigger || def.Metric != w.metric {
			t.Fatalf("%s trigger/metric=%q/%q 期望 %q/%q",
				w.id, def.Trigger, def.Metric, w.trigger, w.metric)
		}
		if len(def.Outputs) != len(w.outputs) {
			t.Fatalf("%s outputs 数=%d 期望 %d", w.id, len(def.Outputs), len(w.outputs))
		}
		for j, wo := range w.outputs {
			got := def.Outputs[j]
			if got.Key != wo.key || got.Name != wo.name || got.Unit != wo.unit || got.Chart != wo.chart {
				t.Fatalf("%s output[%d]=%#v 期望 %#v", w.id, j,
					outputMeta{got.Key, got.Name, got.Unit, got.Chart}, wo)
			}
		}
	}
}
