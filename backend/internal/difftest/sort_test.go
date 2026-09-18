package difftest

import (
	"math/rand"
	"strings"
	"testing"
)

// 场景①：声明 sort_arrays 后数组顺序不同 → PASS（按规范化 JSON 排序后一致）。
func TestRunSortArraysDeclaredPasses(t *testing.T) {
	b := stubJSON(t, `{"data":{"collectors":[{"agent_name":"gpu","fields":["a"]},{"agent_name":"cpumem_collector","fields":["b"]}]},"meta":{}}`)
	tg := stubJSON(t, `{"data":{"collectors":[{"agent_name":"cpumem_collector","fields":["b"]},{"agent_name":"gpu","fields":["a"]}]},"meta":{}}`)
	rep := Run([]Case{{
		Name: "s1", Face: "thirdparty", Path: "/schema", Expect: "json",
		SortArrays: []string{"data.collectors"},
	}}, baseOpts(b.URL, tg.URL, nil))

	if c := rep.Cases[0]; c.Status != StatusPass {
		t.Fatalf("status = %q (diff=%+v), want pass", c.Status, c.FirstDiff)
	}
}

// 场景②：未声明 sort_arrays 时顺序不同 → FAIL（默认严格保序）。
func TestRunSortArraysUndeclaredFails(t *testing.T) {
	b := stubJSON(t, `{"data":{"collectors":[{"agent_name":"gpu"},{"agent_name":"cpumem_collector"}]},"meta":{}}`)
	tg := stubJSON(t, `{"data":{"collectors":[{"agent_name":"cpumem_collector"},{"agent_name":"gpu"}]},"meta":{}}`)
	rep := Run([]Case{{Name: "s2", Path: "/schema", Expect: "json"}},
		baseOpts(b.URL, tg.URL, nil))

	c := rep.Cases[0]
	if c.Status != StatusFail {
		t.Fatalf("status = %q, want fail", c.Status)
	}
	if c.FirstDiff == nil || c.FirstDiff.Path != "frames[0].data.collectors[0].agent_name" {
		t.Fatalf("first_diff = %+v, want frames[0].data.collectors[0].agent_name", c.FirstDiff)
	}
}

// 场景③：路径不存在 / 中途非 map / 目标非数组 → 原样比较，不 panic。
func TestRunSortArraysInvalidPathsNoPanic(t *testing.T) {
	body := `{"data":{"collectors":[{"agent_name":"gpu"},{"agent_name":"cpumem"}],"version":7}}`
	same := stubJSON(t, body)
	rep := Run([]Case{{
		Name: "s3", Path: "/schema", Expect: "json",
		SortArrays: []string{"no.such.path", "data.collectors.deeper", "data.version", "data"},
	}}, baseOpts(same.URL, same.URL, nil))
	if c := rep.Cases[0]; c.Status != StatusPass {
		t.Fatalf("status = %q, want pass（一致响应 + 无效排序路径不影响结果）", c.Status)
	}

	// 顺序不同 + 仅无效路径 → 仍 FAIL（排序未生效、无 error、无 panic）
	b := stubJSON(t, body)
	tg := stubJSON(t, `{"data":{"collectors":[{"agent_name":"cpumem"},{"agent_name":"gpu"}],"version":7}}`)
	rep = Run([]Case{{
		Name: "s3b", Path: "/schema", Expect: "json",
		SortArrays: []string{"no.such.path", "data.collectors.deeper"},
	}}, baseOpts(b.URL, tg.URL, nil))
	if c := rep.Cases[0]; c.Status != StatusFail {
		t.Fatalf("status = %q, want fail（无效路径不排序）", c.Status)
	}
}

// NDJSON 逐帧同样应用 sort_arrays：帧内 records 顺序不同 → 声明后 PASS。
func TestRunSortArraysNDJSONPerFrame(t *testing.T) {
	b := stubJSON(t, "{\"type\":\"meta\"}\n{\"type\":\"records\",\"records\":[{\"host\":\"n2\"},{\"host\":\"n1\"}]}\n{\"type\":\"done\"}\n")
	tg := stubJSON(t, "{\"type\":\"meta\"}\n{\"type\":\"records\",\"records\":[{\"host\":\"n1\"},{\"host\":\"n2\"}]}\n{\"type\":\"done\"}\n")
	rep := Run([]Case{{
		Name: "s4", Path: "/s", Expect: "ndjson",
		SortArrays: []string{"records"},
	}}, baseOpts(b.URL, tg.URL, nil))

	if c := rep.Cases[0]; c.Status != StatusPass {
		t.Fatalf("status = %q (diff=%+v), want pass", c.Status, c.FirstDiff)
	}
}

// 排序必须发生在白名单剔除之后：元素含漂移 id 时，排序键不受 id 影响。
func TestApplySortPathsAfterWhitelist(t *testing.T) {
	wl := BuildWhitelist(nil)
	frames, err := NormalizeJSON([]byte(
		`{"items":[{"id":"zzz","name":"a"},{"id":"aaa","name":"b"}]}`), wl)
	if err != nil {
		t.Fatal(err)
	}
	ApplySortPaths(frames[0], []string{"items"})
	if got := Summarize(frames[0]); got != `{"items":[{"name":"a"},{"name":"b"}]}` {
		t.Fatalf("sorted = %s, want 按 name 排序（id 已剔除）", got)
	}
}

// 单元级：非 map 帧根 / 空路径段 → 直接返回不 panic。
func TestApplySortPathsEdgeCases(t *testing.T) {
	ApplySortPaths([]any{1, 2}, []string{"a.b"})        // 帧根是数组
	ApplySortPaths("scalar", []string{"a"})             // 帧根是标量
	ApplySortPaths(nil, []string{"a"})                  // 帧根是 null
	ApplySortPaths(map[string]any{}, []string{"", "x"}) // 空路径段
	ApplySortPaths(map[string]any{}, nil)               // 无路径
}

func TestCanonicalJSONNotTruncated(t *testing.T) {
	long := map[string]any{"pad": make([]int, 600)}
	for i := range long["pad"].([]int) {
		long["pad"].([]int)[i] = 1
	}
	if s := canonicalJSON(long); len(s) <= summarizeLimit {
		t.Fatalf("canonicalJSON 被截断: len=%d", len(s))
	}
}

// collectors 样本（真机 /schema 的 6 个 agent_name，复现确定性缺陷的最小规模）
var collectorNames = []string{
	"fs_metadata_collector", "cpumem_collector", "gpu",
	"net", "io_collector", "new_io_usage_collector",
}

func collectorsJSON(t *testing.T, names []string) []any {
	t.Helper()
	wl := BuildWhitelist(nil)
	frames, err := NormalizeJSON([]byte(`{"collectors":[`+
		strings.Join(mapStr(names, func(n string) string { return `{"agent_name":"` + n + `"}` }), ",")+`]}`), wl)
	if err != nil {
		t.Fatal(err)
	}
	return frames[0].(map[string]any)["collectors"].([]any)
}

func mapStr(in []string, f func(string) string) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = f(v)
	}
	return out
}

// 回归：6 元素、同一集合、两种输入顺序 → 排序后逐元素一致。
// 旧实现（静态 keys + sort.SliceStable）在该规模下结果依赖输入顺序。
func TestSortArrayCanonicalOrderIndependent(t *testing.T) {
	orderA := []string{"fs_metadata_collector", "cpumem_collector", "gpu", "net", "io_collector", "new_io_usage_collector"}
	orderB := []string{"io_collector", "fs_metadata_collector", "new_io_usage_collector", "cpumem_collector", "gpu", "net"}

	a := collectorsJSON(t, orderA)
	b := collectorsJSON(t, orderB)
	sortArrayCanonical(a)
	sortArrayCanonical(b)

	for i := range a {
		if canonicalJSON(a[i]) != canonicalJSON(b[i]) {
			t.Fatalf("pos %d: A=%s B=%s，排序结果依赖输入顺序", i, canonicalJSON(a[i]), canonicalJSON(b[i]))
		}
	}
}

// 排序结果必须等于 canonicalJSON 字典序的期望序列，而非仅两侧相等。
func TestSortArrayCanonicalMatchesLexicographicExpectation(t *testing.T) {
	want := []string{"cpumem_collector", "fs_metadata_collector", "gpu", "io_collector", "net", "new_io_usage_collector"}

	for _, input := range [][]string{collectorNames, want, {"new_io_usage_collector", "net", "io_collector", "gpu", "fs_metadata_collector", "cpumem_collector"}} {
		arr := collectorsJSON(t, input)
		sortArrayCanonical(arr)
		for i, name := range want {
			if got := canonicalJSON(arr[i]); got != `{"agent_name":"`+name+`"}` {
				t.Fatalf("input=%v pos %d = %s, want agent_name=%q", input, i, got, name)
			}
		}
	}
}

// 随机 shuffle 多轮：任何输入顺序排序后都得到同一确定序列。
func TestSortArrayCanonicalShuffleStable(t *testing.T) {
	want := []string{"cpumem_collector", "fs_metadata_collector", "gpu", "io_collector", "net", "new_io_usage_collector"}
	rng := rand.New(rand.NewSource(42)) // 固定种子保证可复现

	for round := 0; round < 50; round++ {
		input := append([]string(nil), collectorNames...)
		rng.Shuffle(len(input), func(i, j int) { input[i], input[j] = input[j], input[i] })

		arr := collectorsJSON(t, input)
		sortArrayCanonical(arr)
		for i, name := range want {
			if got := canonicalJSON(arr[i]); got != `{"agent_name":"`+name+`"}` {
				t.Fatalf("round %d pos %d = %s, want agent_name=%q", round, i, got, name)
			}
		}
	}
}
