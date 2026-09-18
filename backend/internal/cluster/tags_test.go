package cluster

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joblens/tap/internal/model"
)

func TestResolveTagsCondorSemantics(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "mappings.yaml")
	if err := os.WriteFile(p, []byte(sampleYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadMappings(p)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := m.Entry("cm01.ihep.ac.cn, schedd04.ihep.ac.cn")
	if !ok {
		t.Fatal("entry missing")
	}
	meta := condorMeta("scheduler@schedd12.ihep.ac.cn", "scheduler@schedd07.ihep.ac.cn")

	// 1) 命中用户组 → group_schedd_map 对应 schedd（去重、确定性顺序）
	if got := ResolveTags(meta, entry, []string{"juno"}); len(got) != 1 || got[0] != "scheduler@schedd12.ihep.ac.cn" {
		t.Fatalf("group match tags=%v", got)
	}
	// 2) 无用户组 → fallback_schedd
	if got := ResolveTags(meta, entry, nil); len(got) != 1 || got[0] != "scheduler@schedd06.ihep.ac.cn" {
		t.Fatalf("fallback tags=%v", got)
	}
	// 3) 用户组全不匹配 → fallback_schedd
	if got := ResolveTags(meta, entry, []string{"no-such-group"}); len(got) != 1 || got[0] != "scheduler@schedd06.ihep.ac.cn" {
		t.Fatalf("unmatched group tags=%v", got)
	}
	// 4) 无 fallback 且无匹配 → scheme tags 原样
	noFallback := MappingEntry{GroupScheddMap: map[string]string{"other": "scheduler@x"}}
	if got := ResolveTags(meta, noFallback, nil); len(got) != 2 {
		t.Fatalf("scheme tags fallback=%v", got)
	}
	// 5) slurm → scheme tags 原样
	slurm := &model.ClusterMeta{Name: "IHEPSlurm", Type: "slurm", Tags: []string{"t1"}, Enabled: true}
	if got := ResolveTags(slurm, MappingEntry{}, nil); len(got) != 1 || got[0] != "t1" {
		t.Fatalf("slurm tags=%v", got)
	}
}

func TestResolveTagsMultipleGroupsDedupSorted(t *testing.T) {
	// 多用户组命中多个 schedd：去重（g1/g3 同 schedd）并按字典序排序，保证确定性
	entry := MappingEntry{GroupScheddMap: map[string]string{
		"g1": "scheduler@schedd10",
		"g2": "scheduler@schedd07",
		"g3": "scheduler@schedd10",
	}}
	got := ResolveTags(condorMeta("t"), entry, []string{"g3", "g2", "g1"})
	want := []string{"scheduler@schedd07", "scheduler@schedd10"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("tags=%v want=%v", got, want)
	}
}

func TestResolveTagsDoesNotMutateSchemeTags(t *testing.T) {
	meta := condorMeta("a", "b")
	noFallback := MappingEntry{GroupScheddMap: map[string]string{"g": "s@x"}}
	got := ResolveTags(meta, noFallback, nil)
	if len(got) != 2 {
		t.Fatalf("scheme tags fallback=%v", got)
	}
	got[0] = "mutated"
	if meta.Tags[0] != "a" {
		t.Fatalf("ResolveTags must not alias meta.Tags: %v", meta.Tags)
	}
}
