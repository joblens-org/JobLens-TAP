package share

import "testing"

func TestClusterRefsUsesExplicitAuthorization(t *testing.T) {
	for _, refs := range [][]string{{"c:mine"}, {}} {
		// Given：授权引用与泛集群 tag 不同，空引用也不得回退。
		input := RelayInput{ClusterName: "c", ClusterType: "slurm", Tags: []string{"foreign"}, AuthorizedRefs: refs}
		// When：解析下游引用。
		got := ClusterRefs(input)
		// Then：仅使用显式范围，返回值也不能修改输入。
		if len(got) != len(refs) {
			t.Fatalf("refs=%v got=%v", refs, got)
		}
		if len(got) > 0 {
			if got[0] != "c:mine" {
				t.Fatalf("got=%v", got)
			}
			got[0] = "mutated"
			if input.AuthorizedRefs[0] != "c:mine" {
				t.Fatal("authorization mutated")
			}
		}
	}
}
