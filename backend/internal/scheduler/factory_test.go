// factory_test.go Provider 工厂分派测试。
// 需求来源：task-5-brief.md Step 5.3；分派语义对齐 legacy factory.py:46-52。
package scheduler

import (
	"testing"

	"github.com/joblens/tap/internal/config"
)

func TestNewProviderDispatch(t *testing.T) {
	cases := []struct {
		name        string
		clusterType string
		cfg         *config.VizConfig
		wantName    string
	}{
		{
			name:        "condor + restd → condor-restd",
			clusterType: "condor",
			cfg:         &config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: "http://h:1"},
			wantName:    "condor-restd",
		},
		{
			name:        "condor + command → condor-cli",
			clusterType: "condor",
			cfg:         &config.VizConfig{CondorBackend: "command"},
			wantName:    "condor-cli",
		},
		{
			name:        "slurm + restd → slurm-restd",
			clusterType: "slurm",
			cfg:         &config.VizConfig{SlurmBackend: "restd", SlurmRestdBaseURL: "http://s:1", SlurmAPIVersion: "v0.0.44"},
			wantName:    "slurm-restd",
		},
		{
			name:        "slurm + command → slurm-cli",
			clusterType: "slurm",
			cfg:         &config.VizConfig{SlurmBackend: "command"},
			wantName:    "slurm-cli",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := NewProvider(c.cfg, c.clusterType)
			if err != nil {
				t.Fatal(err)
			}
			if p.Name() != c.wantName {
				t.Errorf("Name()=%q want %q", p.Name(), c.wantName)
			}
		})
	}
}

// TestNewProviderUnsupportedType 未知集群类型报错
// （对齐 factory.py:52 ValueError "Unsupported cluster type"）。
func TestNewProviderUnsupportedType(t *testing.T) {
	if _, err := NewProvider(&config.VizConfig{}, "pbs"); err == nil {
		t.Error("未知集群类型应报错")
	}
}
