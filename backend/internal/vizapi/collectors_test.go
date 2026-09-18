// collectors_test.go 移植 legacy/backend/tests/test_collector_registry.py 的
// /collectors 端点断言（envelope、5 个采集器、元数据、outputs 投影）。
package vizapi

import (
	"net/http"
	"testing"
)

// collectorOutputWant 是单个 output 的期望元数据。
type collectorOutputWant struct {
	key, name, unit, chart string
}

// collectorsWant 是全部采集器的期望元数据（逐字对齐 legacy 插件类）。
var collectorsWant = []struct {
	id, trigger, metric, section string
	outputs                      []collectorOutputWant
}{
	{
		id: "cpumem", trigger: "cpumem_collector", metric: "cpu,mem", section: "resources",
		outputs: []collectorOutputWant{
			{"job_cpu", "CPU Usage", "percent", "line"},
			{"job_mem", "Memory Usage", "bytes", "line"},
		},
	},
	{
		id: "net", trigger: "net_collector", metric: "net", section: "network",
		outputs: []collectorOutputWant{
			{"job_net", "Network Speed", "bytes_per_sec", "line"},
		},
	},
	{
		id: "gpu", trigger: "gpu_collector", metric: "gpu", section: "gpu",
		outputs: []collectorOutputWant{
			{"job_gpu", "GPU Monitoring", "percent", "line"},
		},
	},
	{
		id: "new_io_usage", trigger: "new_io_usage_collector",
		metric: "io_read_speed,io_write_speed", section: "fileio",
		outputs: []collectorOutputWant{
			{"job_io", "File IO", "bytes_per_sec", "line"},
			{"job_io_latency", "IO Latency Distribution", "count", "line"},
		},
	},
	{
		id: "fs_metadata", trigger: "fs_metadata_collector",
		metric: "fsmeta_ops_rate", section: "fsmetadata",
		outputs: []collectorOutputWant{
			{"job_fsmeta", "Filesystem Metadata Operations", "count", "line"},
		},
	},
}

// getCollectors 请求 /collectors 并返回 data.collectors 数组。
func getCollectors(t *testing.T, env *dashboardTestEnv) []any {
	t.Helper()
	rec := env.requestJSON(http.MethodGet, "/api/v2/joblens/collectors", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP=%d want=200", rec.Code)
	}
	body := decodeJSONBody(t, rec)
	if body["status"] != "200" || body["msg"] != "success" {
		t.Fatalf("status/msg=%v/%v", body["status"], body["msg"])
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 非对象: %v", body["data"])
	}
	collectors, ok := data["collectors"].([]any)
	if !ok {
		t.Fatalf("data.collectors 非数组: %v", data["collectors"])
	}
	return collectors
}

func TestCollectorsEndpointEnvelope(t *testing.T) {
	env := newDashboardTestEnv(t, "disabled")
	collectors := getCollectors(t, env)
	if len(collectors) != len(collectorsWant) {
		t.Fatalf("collectors=%d want=%d", len(collectors), len(collectorsWant))
	}
}

func TestCollectorsOrderAndMetadata(t *testing.T) {
	env := newDashboardTestEnv(t, "disabled")
	collectors := getCollectors(t, env)
	for i, want := range collectorsWant {
		raw, ok := collectors[i].(map[string]any)
		if !ok {
			t.Fatalf("collector[%d] 非对象: %#v", i, collectors[i])
		}
		if raw["id"] != want.id || raw["trigger"] != want.trigger ||
			raw["metric"] != want.metric || raw["section"] != want.section {
			t.Fatalf("collector[%d]=%v want=%+v", i, raw, want)
		}
		outputs, ok := raw["outputs"].([]any)
		if !ok || len(outputs) != len(want.outputs) {
			t.Fatalf("%s outputs=%v want=%d", want.id, raw["outputs"], len(want.outputs))
		}
		for j, wo := range want.outputs {
			out, ok := outputs[j].(map[string]any)
			if !ok {
				t.Fatalf("%s output[%d] 非对象: %#v", want.id, j, outputs[j])
			}
			if len(out) != 4 {
				t.Fatalf("%s output[%d] 字段数=%d want=4: %v", want.id, j, len(out), out)
			}
			if out["key"] != wo.key || out["name"] != wo.name ||
				out["unit"] != wo.unit || out["chart"] != wo.chart {
				t.Fatalf("%s output[%d]=%v want=%+v", want.id, j, out, wo)
			}
		}
	}
}

func TestCollectorsOutputsExcludeInternals(t *testing.T) {
	env := newDashboardTestEnv(t, "disabled")
	for _, raw := range getCollectors(t, env) {
		collector := raw.(map[string]any)
		for _, outRaw := range collector["outputs"].([]any) {
			out := outRaw.(map[string]any)
			for _, forbidden := range []string{"transform", "source", "transform_name", "fields"} {
				if _, ok := out[forbidden]; ok {
					t.Fatalf("collector %v 的 output 泄露内部字段 %s: %v", collector["id"], forbidden, out)
				}
			}
			for key := range out {
				switch key {
				case "key", "name", "unit", "chart":
				default:
					t.Fatalf("collector %v 的 output 含未知键 %s: %v", collector["id"], key, out)
				}
			}
		}
	}
}

func TestCollectorsOutputUnitsAreValid(t *testing.T) {
	env := newDashboardTestEnv(t, "disabled")
	validUnits := map[string]bool{"percent": true, "bytes": true, "bytes_per_sec": true, "count": true}
	for _, raw := range getCollectors(t, env) {
		collector := raw.(map[string]any)
		for _, outRaw := range collector["outputs"].([]any) {
			out := outRaw.(map[string]any)
			unit, _ := out["unit"].(string)
			if !validUnits[unit] {
				t.Fatalf("collector %v output %v unit=%q 非法", collector["id"], out["key"], unit)
			}
		}
	}
}
