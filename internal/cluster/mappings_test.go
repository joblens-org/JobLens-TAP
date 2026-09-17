package cluster

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joblens/tap/internal/model"
)

// sampleYAML 与生产 cluster_mappings.example.yaml 同构：顶层 map（cluster_name → 条目）
const sampleYAML = `
"cm01.ihep.ac.cn, schedd04.ihep.ac.cn":
  pool: cm01.ihep.ac.cn
  fallback_schedd: scheduler@schedd06.ihep.ac.cn
  group_schedd_map:
    lhaaso: scheduler@schedd07.ihep.ac.cn
    juno: scheduler@schedd12.ihep.ac.cn
pvm069.ihep.ac.cn:
  pool: pvm069.ihep.ac.cn
  fallback_schedd: scheduler@pvm069.ihep.ac.cn
slurm_cluster_2:
  slurm_conf: slurm_config/ihep_slurm.conf
`

func condorMeta(tags ...string) *model.ClusterMeta {
	return &model.ClusterMeta{Name: "cm01.ihep.ac.cn, schedd04.ihep.ac.cn", Type: "condor", Tags: tags, Enabled: true}
}

func TestValidateMappingsRequiredFields(t *testing.T) {
	m, err := LoadMappingsFromBytes([]byte(sampleYAML))
	if err != nil {
		t.Fatal(err)
	}
	// enabled 集群缺 mappings 条目 → 报错
	if err := m.Validate([]*model.ClusterMeta{{Name: "no-such-cluster", Type: "condor", Enabled: true}}); err == nil {
		t.Fatal("expected error for cluster missing mapping entry")
	}
	// condor 缺 pool → 报错
	noPool := &Mappings{entries: map[string]MappingEntry{"c": {FallbackSchedd: "s"}}}
	if err := noPool.Validate([]*model.ClusterMeta{{Name: "c", Type: "condor", Enabled: true}}); err == nil {
		t.Fatal("expected error for condor missing pool")
	}
	// slurm 缺 slurm_conf → 报错
	noConf := &Mappings{entries: map[string]MappingEntry{"s": {}}}
	if err := noConf.Validate([]*model.ClusterMeta{{Name: "s", Type: "slurm", Enabled: true}}); err == nil {
		t.Fatal("expected error for slurm missing slurm_conf")
	}
	// disabled 集群跳过校验
	if err := m.Validate([]*model.ClusterMeta{{Name: "disabled-cluster", Type: "condor", Enabled: false}}); err != nil {
		t.Fatalf("disabled cluster should be skipped: %v", err)
	}
}

func TestLoadMappingsFromFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "mappings.yaml")
	if err := os.WriteFile(p, []byte(sampleYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadMappings(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Entry("slurm_cluster_2"); !ok {
		t.Fatal("slurm_cluster_2 entry missing")
	}
}

func TestLoadMappingsFileNotFound(t *testing.T) {
	if _, err := LoadMappings(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Fatal("expected error for missing mappings file")
	}
}

func TestLoadMappingsFromBytesEmpty(t *testing.T) {
	// 空文档 / 空对象 / null 均归一为空 mappings，不报错
	for _, raw := range []string{"", "{}", "null"} {
		m, err := LoadMappingsFromBytes([]byte(raw))
		if err != nil {
			t.Fatalf("raw=%q unexpected error: %v", raw, err)
		}
		if _, ok := m.Entry("any"); ok {
			t.Fatalf("raw=%q expected empty mappings", raw)
		}
	}
}

func TestLoadMappingsFromBytesNonMapping(t *testing.T) {
	// 顶层不是 map（如 YAML 列表）→ 报错，对齐 legacy "必须是 YAML mapping"
	if _, err := LoadMappingsFromBytes([]byte("- a\n- b")); err == nil {
		t.Fatal("expected error for top-level non-mapping YAML")
	}
}

func TestValidateMappingsEmptyMappings(t *testing.T) {
	// mappings 整体为空也报错（对齐 validate_cluster_mappings 的开头检查）
	m := &Mappings{}
	if err := m.Validate(nil); err == nil {
		t.Fatal("expected error for empty mappings")
	}
	empty, err := LoadMappingsFromBytes([]byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if err := empty.Validate([]*model.ClusterMeta{{Name: "c", Type: "condor", Enabled: true}}); err == nil {
		t.Fatal("expected error for empty mappings with enabled clusters")
	}
}

func TestValidateMappingsUnknownType(t *testing.T) {
	m := &Mappings{entries: map[string]MappingEntry{"x": {Pool: "p"}}}
	err := m.Validate([]*model.ClusterMeta{{Name: "x", Type: "pbs", Enabled: true}})
	if err == nil || !strings.Contains(err.Error(), "pbs") {
		t.Fatalf("expected unknown cluster_type error, got %v", err)
	}
}

func TestValidateMappingsAggregateErrors(t *testing.T) {
	// c1 有 pool 但缺 group_schedd_map 与 fallback_schedd；c2 无条目；两处错误需聚合返回
	m := &Mappings{entries: map[string]MappingEntry{"c1": {Pool: "p"}}}
	err := m.Validate([]*model.ClusterMeta{
		{Name: "c1", Type: "condor", Enabled: true},
		{Name: "c2", Type: "condor", Enabled: true},
	})
	if err == nil {
		t.Fatal("expected aggregated error")
	}
	for _, want := range []string{"c1", "c2"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("aggregated error should mention %q: %v", want, err)
		}
	}
}

func TestValidateMappingsValidConfigs(t *testing.T) {
	m := &Mappings{entries: map[string]MappingEntry{
		"c": {Pool: "p", FallbackSchedd: "s"},
		"s": {SlurmConf: "/etc/slurm.conf"},
	}}
	err := m.Validate([]*model.ClusterMeta{
		{Name: "c", Type: "condor", Enabled: true},
		{Name: "s", Type: "slurm", Enabled: true},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestResolveSlurmConfPaths(t *testing.T) {
	// 绝对路径原样返回
	if got := ResolveSlurmConf(MappingEntry{SlurmConf: "/abs/slurm.conf"}, "/pkg"); got != "/abs/slurm.conf" {
		t.Fatalf("abs path = %q", got)
	}
	// 相对路径基于 packageDir 转绝对
	if got := ResolveSlurmConf(MappingEntry{SlurmConf: "slurm_config/ihep_slurm.conf"}, "/pkg"); got != filepath.Join("/pkg", "slurm_config/ihep_slurm.conf") {
		t.Fatalf("rel path = %q", got)
	}
	// 空 slurm_conf 保持为空
	if got := ResolveSlurmConf(MappingEntry{}, "/pkg"); got != "" {
		t.Fatalf("empty conf = %q", got)
	}
	// packageDir 为空时回退当前工作目录（对齐 get_package_dir 缺省）
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got := ResolveSlurmConf(MappingEntry{SlurmConf: "a.conf"}, ""); got != filepath.Join(wd, "a.conf") {
		t.Fatalf("cwd fallback = %q, want %q", got, filepath.Join(wd, "a.conf"))
	}
}
