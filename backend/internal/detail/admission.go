package detail

import (
	"strings"
	"sync"

	"github.com/joblens/tap/internal/service"
)

// QueryLane 准入车道：agent 车道（外部 Agent 批量拉取）在 subject/cluster 维度各保留 1 个交互余量。
type QueryLane string

const (
	LaneDetail QueryLane = "detail"
	LaneAgent  QueryLane = "agent"
)

// QueryIdentity 流身份（cluster 为原始 cluster 参数，可逗号分隔多个集群名）。
type QueryIdentity struct {
	Subject string
	Cluster string
	Lane    QueryLane
}

// AdmissionLimits 准入门限（对齐 legacy StreamSettings total/agent/subject/cluster）。
type AdmissionLimits struct {
	Total   int
	Agent   int
	Subject int
	Cluster int
}

// DefaultAdmissionLimits 对齐 legacy 默认值：12/8/2/10。
func DefaultAdmissionLimits() AdmissionLimits {
	return AdmissionLimits{Total: 12, Agent: 8, Subject: 2, Cluster: 10}
}

// Admission 单进程并发准入计数（无等待队列；超限立即拒绝）。
// 语义逐条对齐 legacy tap/stream_budget.py：
//   - total：全局并发流上限；
//   - agent：agent 车道并发上限；
//   - subject/cluster：每 subject / 每 cluster 名并发上限，agent 车道各保留 1 个余量；
//   - cluster 按原始逗号切分计数（与 legacy 一致，不做空白归一化）。
type Admission struct {
	mu       sync.Mutex
	limits   AdmissionLimits
	active   int
	agents   int
	subjects map[string]int
	clusters map[string]int
}

// NewAdmission 构造准入计数；零值/负值维度回退默认门限。
func NewAdmission(limits AdmissionLimits) *Admission {
	def := DefaultAdmissionLimits()
	if limits.Total <= 0 {
		limits.Total = def.Total
	}
	if limits.Agent <= 0 {
		limits.Agent = def.Agent
	}
	if limits.Subject <= 0 {
		limits.Subject = def.Subject
	}
	if limits.Cluster <= 0 {
		limits.Cluster = def.Cluster
	}
	return &Admission{limits: limits, subjects: map[string]int{}, clusters: map[string]int{}}
}

// Enter 尝试准入；拒绝返回 *service.QueryError(429, kind=AdmissionError)。
// nil 接收者安全（不启用准入）。
func (a *Admission) Enter(id QueryIdentity) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	bulkInt := 0
	if id.Lane == LaneAgent {
		bulkInt = 1
	}
	if a.active >= a.limits.Total ||
		(bulkInt == 1 && a.agents >= a.limits.Agent) ||
		a.subjects[id.Subject] >= a.limits.Subject-bulkInt {
		return errAdmissionRejected()
	}
	for _, name := range strings.Split(id.Cluster, ",") {
		if a.clusters[name] >= a.limits.Cluster-bulkInt {
			return errAdmissionRejected()
		}
	}
	a.active++
	a.agents += bulkInt
	a.subjects[id.Subject]++
	for _, name := range strings.Split(id.Cluster, ",") {
		a.clusters[name]++
	}
	return nil
}

// Leave 释放准入计数；与 Enter 成对（no-op 安全）。
func (a *Admission) Leave(id QueryIdentity) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active > 0 {
		a.active--
	}
	if id.Lane == LaneAgent && a.agents > 0 {
		a.agents--
	}
	if n := a.subjects[id.Subject] - 1; n > 0 {
		a.subjects[id.Subject] = n
	} else {
		delete(a.subjects, id.Subject)
	}
	for _, name := range strings.Split(id.Cluster, ",") {
		if n := a.clusters[name] - 1; n > 0 {
			a.clusters[name] = n
		} else {
			delete(a.clusters, name)
		}
	}
}

func errAdmissionRejected() error {
	return service.NewQueryError(service.StatusTooManyRequests, "AdmissionError", "too many concurrent streams")
}
