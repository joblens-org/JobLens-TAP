// Package admin 聚合管理员可见的注册节点、配置、作业和采样证据。
package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

var Collectors = []string{"cpumem", "net", "gpu", "new_io_usage", "fs_metadata"}

type Diagnostic struct {
	Status string         `json:"status"`
	Error  string         `json:"error,omitempty"`
	Data   map[string]any `json:"data,omitempty"`
}
type Diagnostics struct {
	RPC        Diagnostic `json:"rpc"`
	Collectors Diagnostic `json:"collectors"`
	Writers    Diagnostic `json:"writers"`
}
type Node struct {
	ID                 string      `json:"id"`
	Hostname           string      `json:"hostname"`
	ClusterNames       []string    `json:"cluster_names"`
	Tags               []string    `json:"tags"`
	Status             string      `json:"status"`
	SchedulerState     string      `json:"scheduler_state,omitempty"`
	ConfigMatch        string      `json:"config_match"`
	Hardware           Hardware    `json:"hardware"`
	RunningJobs        int         `json:"running_jobs"`
	LastSampleAt       *string     `json:"last_sample_at"`
	CollectionStatus   string      `json:"collection_status"`
	Diagnostics        Diagnostics `json:"diagnostics"`
	endpoints          []registryService
	registrations      []map[string]any
	registrationStatus string
}
type CollectorEvidence struct {
	Registration string  `json:"registration"`
	SampleStatus string  `json:"sample_status"`
	LatestAt     string  `json:"latest_at,omitempty"`
	PeriodMS     float64 `json:"period_ms,omitempty"`
}
type StepEvidence struct {
	StepID     string                       `json:"step_id"`
	Collectors map[string]CollectorEvidence `json:"collectors"`
}
type NodeRef struct {
	Hostname   string                       `json:"hostname"`
	NodeID     string                       `json:"node_id,omitempty"`
	InScope    bool                         `json:"in_scope"`
	Steps      []StepEvidence               `json:"steps"`
	Collectors map[string]CollectorEvidence `json:"collectors"`
}
type Metrics struct {
	CPUCores         *float64 `json:"cpu_cores"`
	RSSBytes         *float64 `json:"rss_bytes"`
	IOBytesPerSecond *float64 `json:"io_bytes_per_second"`
}
type Job struct {
	jobs.AdminJob
	Key           string    `json:"key"`
	NodeRefs      []NodeRef `json:"node_refs"`
	Metrics       Metrics   `json:"metrics"`
	BatchEligible bool      `json:"batch_eligible"`
}
type Summary struct {
	RegisteredNodes   int            `json:"registered_nodes"`
	ConfigKnownNodes  int            `json:"config_known_nodes"`
	PhysicalCores     *int64         `json:"physical_cores"`
	Threads           *int64         `json:"threads"`
	MemoryBytes       *int64         `json:"memory_bytes"`
	SystemMemoryBytes *int64         `json:"system_memory_bytes"`
	GPUCount          *int64         `json:"gpu_count"`
	StatusCounts      map[string]int `json:"status_counts"`
	CPUModels         map[string]int `json:"cpu_models"`
	GPUModels         map[string]int `json:"gpu_models"`
	JobStatusCounts   map[string]int `json:"job_status_counts"`
	UserCounts        map[string]int `json:"user_counts"`
	InScopeInstances  int            `json:"in_scope_instances"`
	SampledInstances  int            `json:"sampled_instances"`
	CoverageComplete  bool           `json:"coverage_complete"`
}
type Overview struct {
	JobFilter   jobs.AdminJobFilter `json:"job_filter"`
	GeneratedAt string              `json:"generated_at"`
	Clusters    []jobs.ClusterInfo  `json:"clusters"`
	Collectors  []string            `json:"collectors"`
	Nodes       []Node              `json:"nodes"`
	Jobs        []Job               `json:"jobs"`
	Sources     []jobs.AdminSource  `json:"sources"`
	Summary     Summary             `json:"summary"`
	Top         map[string][]Job    `json:"top"`
}
type Sample struct {
	ClusterName, Tag, JobID, Host, Step, Collector, Owner string
	At                                                    time.Time
	PeriodMS                                              float64
	Metrics                                               Metrics
}
type Dependencies struct {
	RegistryURL   string
	InventoryPath string
	Config        *config.Config
	Store         *store.Store
	HTTPClient    *http.Client
	// Control 采集控制下发器；缺省时按 HTTPClient/Now 构造。
	Control *service.ControlDispatcher
	Clusters func() []jobs.ClusterInfo
	// ClusterTokens 动态读取集群 scheme 的 trigger_token；nil 或返回空串=不注入。
	// 禁止改为缓存值——集群配置动态刷新。
	ClusterTokens func(clusterName string) string
	Scheduler     func(context.Context, string, jobs.AdminJobFilter) (jobs.AdminClusterSnapshot, error)
	Lookup      func(context.Context, string, string, string) (jobs.AdminJob, error)
	ReadSamples func(context.Context, string, []jobs.AdminJob, time.Time) ([]Sample, error)
	Now         func() time.Time
}

func identity(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
func jobKey(j jobs.AdminJob) string { return identity(j.ClusterName, j.Tag, j.JobID, j.SubmittedAt) }
func parseTime(value string) (time.Time, error) {
	t, e := time.Parse(time.RFC3339Nano, value)
	if e == nil {
		return t, nil
	}
	return time.ParseInLocation("2006-01-02 15:04:05", value, time.FixedZone("UTC+8", 8*3600))
}
