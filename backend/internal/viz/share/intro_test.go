// intro_test.go 移植 legacy/backend/tests/test_intro_endpoint.py 的文档/版本断言。
package share

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/joblens/tap/internal/version"
)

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

// TestDataIntroShape：字段别名与端点清单已收敛到代码单一来源（注册表 / 路由），
// data-intro 只保留双语说明文本（intro/collection/api_usage/polling），
// 不再持有 fields / endpoints 副本。
func TestDataIntroShape(t *testing.T) {
	doc := DataIntro()
	if len(doc) != 2 {
		t.Fatalf("top-level keys=%v", keysOf(doc))
	}
	for _, locale := range []string{"zh", "en"} {
		section, ok := doc[locale].(map[string]any)
		if !ok {
			t.Fatalf("%s 非对象", locale)
		}
		for _, key := range []string{"intro", "collection", "api_usage", "polling"} {
			if _, ok := section[key]; !ok {
				t.Fatalf("%s 缺少键 %s", locale, key)
			}
		}
		if _, ok := section["fields"]; ok {
			t.Fatalf("%s 不应再包含 fields（已收敛到注册表）", locale)
		}
		collection, _ := section["collection"].(string)
		if strings.Contains(collection, "{{") {
			t.Fatalf("%s collection 残留未渲染占位符", locale)
		}
		if !strings.Contains(collection, version.Baseline) {
			t.Fatalf("%s collection 未注入发布基线 %q", locale, version.Baseline)
		}
	}
	if _, ok := doc["endpoints"]; ok {
		t.Fatal("data-intro 不应再包含 endpoints（已收敛到路由 / /skill 手册）")
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	return out
}
