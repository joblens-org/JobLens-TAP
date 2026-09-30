package service

import "testing"

// TestClusterTagFilterMatchesExactOrEmpty 固化容错语义：命中精确 tag 或空 tag，
// 且不匹配其它 tag（跨 tag 隔离仍由 cluster_name/JobID/时间窗共同保证）。
func TestClusterTagFilterMatchesExactOrEmpty(t *testing.T) {
	filter := ClusterTagFilter("scheduler@schedd10.ihep.ac.cn")
	inner, ok := filter["bool"].(map[string]any)
	if !ok {
		t.Fatalf("filter 应为 bool 查询：%#v", filter)
	}
	if inner["minimum_should_match"] != 1 {
		t.Fatalf("minimum_should_match=%v，期望 1", inner["minimum_should_match"])
	}
	should, ok := inner["should"].([]any)
	if !ok || len(should) != 2 {
		t.Fatalf("should=%#v，期望 2 个分支", inner["should"])
	}
	got := map[string]bool{}
	for _, raw := range should {
		clause, _ := raw.(map[string]any)
		term, _ := clause["term"].(map[string]any)
		tag, _ := term[clusterTagField].(string)
		got[tag] = true
	}
	if !got["scheduler@schedd10.ihep.ac.cn"] || !got[""] || len(got) != 2 {
		t.Fatalf("should 分支=%v，期望 {精确 tag, 空串}", got)
	}
}

// TestClusterTagTermsFilterCoversAllTagsAndEmpty 固化多 tag 形态。
func TestClusterTagTermsFilterCoversAllTagsAndEmpty(t *testing.T) {
	inner, _ := ClusterTagTermsFilter([]string{"a", "b"})["bool"].(map[string]any)
	should, _ := inner["should"].([]any)
	if len(should) != 3 {
		t.Fatalf("should 数量=%d，期望 3（a、b、空串）", len(should))
	}
}
