// intro_test.go 移植 legacy/backend/tests/test_intro_endpoint.py 的文档/版本断言。
package share

import (
	"encoding/json"
	"testing"
)

// TestDataIntroVersionMatchesEmbeddedBytes 验证 Go 的规范序列化结果与内嵌
// （Python 生成）的规范 JSON 逐字节一致，防止两端版本号漂移。
func TestDataIntroVersionMatchesEmbeddedBytes(t *testing.T) {
	if DataIntroVersion != embeddedIntroVersion() {
		t.Fatalf("version=%s embedded=%s", DataIntroVersion, embeddedIntroVersion())
	}
	if len(DataIntroVersion) != 16 {
		t.Fatalf("len=%d want=16", len(DataIntroVersion))
	}
}

// TestDataIntroVersionOnlyChangesWithContent 对齐 test_intro_version_only_changes_with_content。
func TestDataIntroVersionOnlyChangesWithContent(t *testing.T) {
	if got := IntroVersion(DataIntro()); got != DataIntroVersion {
		t.Fatalf("IntroVersion(doc)=%s want=%s", got, DataIntroVersion)
	}

	// 深拷贝后修改一处内容 → 版本必须变化。
	raw, err := json.Marshal(DataIntro())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var mutated map[string]any
	if err := json.Unmarshal(raw, &mutated); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	zh, _ := mutated["zh"].(map[string]any)
	zh["intro"] = zh["intro"].(string) + "x"
	if IntroVersion(mutated) == DataIntroVersion {
		t.Fatal("content change did not change version")
	}

	// 同内容深拷贝 → 版本不变。
	var same map[string]any
	if err := json.Unmarshal(raw, &same); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if IntroVersion(same) != DataIntroVersion {
		t.Fatal("same content produced different version")
	}
}

// TestDataIntroShape 对齐 test_data_intro_endpoint_returns_public_static_contract
// 的结构部分：zh/en/endpoints 三键 + 五个 locale 键 + 别名表。
func TestDataIntroShape(t *testing.T) {
	doc := DataIntro()
	if len(doc) != 3 {
		t.Fatalf("top-level keys=%v", keysOf(doc))
	}
	for _, locale := range []string{"zh", "en"} {
		section, ok := doc[locale].(map[string]any)
		if !ok {
			t.Fatalf("%s 非对象", locale)
		}
		for _, key := range []string{"intro", "fields", "collection", "api_usage", "polling"} {
			if _, ok := section[key]; !ok {
				t.Fatalf("%s 缺少键 %s", locale, key)
			}
		}
		fields, _ := section["fields"].(map[string]any)
		want := map[string]string{
			"cpu":          "data.summary.cpuPercent",
			"mem":          "data.summary.mem_rss_kb",
			"io_bytes":     "data.job_total.rchar",
			"metadata_ops": "data.job_metadata_ops_rate",
		}
		if len(fields) != len(want) {
			t.Fatalf("%s fields=%v", locale, fields)
		}
		for alias, path := range want {
			if fields[alias] != path {
				t.Fatalf("%s fields[%s]=%v want=%s", locale, alias, fields[alias], path)
			}
		}
	}
	endpoints, ok := doc["endpoints"].([]any)
	if !ok || len(endpoints) != 7 {
		t.Fatalf("endpoints=%v", doc["endpoints"])
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	return out
}
