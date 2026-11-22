package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
)

type snapshotCache struct {
	at     time.Time
	value  Overview
	filter jobs.AdminJobFilter
}
type Service struct {
	deps            Dependencies
	client          *http.Client
	control         *service.ControlDispatcher
	now             func() time.Time
	ctx             context.Context
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	start           sync.Once
	mu              sync.Mutex
	snapshotMu      sync.Mutex
	snapshots       map[string]snapshotCache
	observations    map[string]nodeObservation
	hardware        map[string]hardwareObservation
	nodeLocks       map[string]nodeGate
	queued          map[string]bool
	nodeQueue       chan Node
	batchQueue      chan string
	preflightSlots  chan struct{}
	dispatchSlots   chan struct{}
	batchStartupErr error
	inventoryLoaded bool
	inventoryAt     time.Time
	inventory       *Inventory
	inventoryErr    error
}

func New(d Dependencies) *Service {
	c := d.HTTPClient
	if c == nil {
		c = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	now := d.Now
	if now == nil {
		now = time.Now
	}
	control := d.Control
	if control == nil {
		// add 不重试：保留“响应不确定后重新读登记”的既有语义。
		control = service.NewControlDispatcher(service.ControlOptions{Client: c})
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{deps: d, client: c, control: control, now: now, ctx: ctx, cancel: cancel, snapshots: map[string]snapshotCache{}, observations: map[string]nodeObservation{}, hardware: map[string]hardwareObservation{}, nodeLocks: map[string]nodeGate{}, queued: map[string]bool{}, nodeQueue: make(chan Node, 512), batchQueue: make(chan string, 128), preflightSlots: make(chan struct{}, 4), dispatchSlots: make(chan struct{}, 2)}
}
func (s *Service) Close() { s.cancel(); s.wg.Wait() }
func (s *Service) clusters() []jobs.ClusterInfo {
	if s.deps.Clusters == nil {
		return []jobs.ClusterInfo{}
	}
	return s.deps.Clusters()
}

// clusterToken 读取集群 scheme 的 trigger_token；未注入 ClusterTokens 时返回空串（不注入）。
func (s *Service) clusterToken(cluster string) string {
	if s.deps.ClusterTokens == nil {
		return ""
	}
	return s.deps.ClusterTokens(cluster)
}
func (s *Service) ensureWorkers() {
	s.start.Do(func() {
		for i := 0; i < 4; i++ {
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				for {
					select {
					case <-s.ctx.Done():
						return
					case n := <-s.nodeQueue:
						ctx, cancel := context.WithTimeout(s.ctx, 25*time.Second)
						s.observeNode(ctx, &n, false)
						s.agentHardware(ctx, n)
						cancel()
						s.mu.Lock()
						delete(s.queued, n.ID)
						s.mu.Unlock()
					}
				}
			}()
		}
		s.startBatchWorkers()
	})
}
func (s *Service) enqueue(n Node) {
	s.mu.Lock()
	if s.queued[n.ID] {
		s.mu.Unlock()
		return
	}
	c, ok := s.observations[observationKey(n)]
	h, hok := s.hardware[n.ID]
	if ok && s.now().Sub(c.at) < time.Minute && hok && s.now().Sub(h.at) < time.Hour {
		s.mu.Unlock()
		return
	}
	s.queued[n.ID] = true
	s.mu.Unlock()
	select {
	case s.nodeQueue <- n:
	default:
		s.mu.Lock()
		delete(s.queued, n.ID)
		s.mu.Unlock()
	}
}
func (s *Service) applyCached(n *Node) {
	s.mu.Lock()
	o, ok := s.observations[observationKey(*n)]
	h := s.hardware[n.ID]
	s.mu.Unlock()
	if ok {
		n.Diagnostics = o.diagnostics
		n.registrations = o.registrations
		n.registrationStatus = o.registrationStatus
	} else {
		n.Diagnostics = Diagnostics{RPC: Diagnostic{Status: "pending"}, Collectors: Diagnostic{Status: "pending"}, Writers: Diagnostic{Status: "pending"}}
		n.registrationStatus = "unknown"
	}
	n.Hardware = mergeHardware(n.Hardware, h.hardware)
}

func (s *Service) Overview(ctx context.Context, clusterName string, filter jobs.AdminJobFilter) (Overview, error) {
	if err := filter.Validate(); err != nil {
		return Overview{}, err
	}
	s.ensureWorkers()
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	if c, ok := s.snapshots[clusterName]; ok && c.filter == filter && s.now().Sub(c.at) < 30*time.Second {
		return cloneOverview(c.value), nil
	}
	services, err := s.listServices(ctx)
	if err != nil {
		return Overview{}, err
	}
	out := Overview{GeneratedAt: s.now().UTC().Format(time.RFC3339Nano), Clusters: s.clusters(), Collectors: append([]string{}, Collectors...), Nodes: s.registryNodes(services), Jobs: []Job{}, Sources: []jobs.AdminSource{{Status: "ok", Tag: "registry", Complete: true}}, Top: map[string][]Job{}}
	out.JobFilter = filter
	// snapshotMu 保护跨集群共享的只读清单及错误缓存。
	if !s.inventoryLoaded || s.now().Sub(s.inventoryAt) >= time.Hour {
		s.inventory, s.inventoryErr = LoadInventory(s.deps.InventoryPath)
		s.inventoryAt = s.now()
		s.inventoryLoaded = true
	}
	inventory, invErr := s.inventory, s.inventoryErr
	if invErr != nil {
		out.Sources = append(out.Sources, jobs.AdminSource{Tag: "inventory", Status: "error", Error: "Inventory snapshot is unavailable or invalid"})
	}
	for i := range out.Nodes {
		n := &out.Nodes[i]
		if inventory != nil {
			n.Hardware, n.ConfigMatch = inventory.Lookup(n.Hostname)
		}
		s.applyCached(n)
		s.enqueue(*n)
	}
	found := clusterName == ""
	complete := true
	allSamples := []Sample{}
	for _, c := range out.Clusters {
		if clusterName != "" && clusterName != c.Name {
			continue
		}
		found = true
		if s.deps.Scheduler == nil {
			complete = false
			out.Sources = append(out.Sources, jobs.AdminSource{ClusterName: c.Name, Status: "unavailable", Error: "Scheduler is not configured"})
			continue
		}
		snap, e := s.deps.Scheduler(ctx, c.Name, filter)
		if e != nil {
			complete = false
			out.Sources = append(out.Sources, jobs.AdminSource{ClusterName: c.Name, Status: "error", Error: e.Error()})
			continue
		}
		complete = complete && snap.Complete
		out.Sources = append(out.Sources, snap.Sources...)
		for _, sn := range snap.Nodes {
			if index := hostIndex(out.Nodes, sn.Name); index >= 0 {
				out.Nodes[index].SchedulerState = sn.State
			}
		}
		for _, j := range snap.Jobs {
			out.Jobs = append(out.Jobs, Job{AdminJob: j, Key: jobKey(j), NodeRefs: []NodeRef{}})
		}
		if s.deps.ReadSamples == nil {
			complete = false
			out.Sources = append(out.Sources, jobs.AdminSource{ClusterName: c.Name, Tag: "samples", Status: "unavailable", Error: "Sample reader is not configured"})
		} else {
			samples, e := s.deps.ReadSamples(ctx, c.Name, snap.Jobs, s.now())
			allSamples = append(allSamples, samples...)
			src := jobs.AdminSource{ClusterName: c.Name, Tag: "samples", Status: "ok", Complete: e == nil}
			if e != nil {
				src.Status = "partial"
				src.Error = e.Error()
				complete = false
			}
			out.Sources = append(out.Sources, src)
		}
	}
	if !found {
		return Overview{}, fmt.Errorf("unknown cluster")
	}
	s.associate(&out, allSamples)
	if clusterName != "" {
		referenced := map[string]bool{}
		for _, job := range out.Jobs {
			for _, ref := range job.NodeRefs {
				if ref.InScope {
					referenced[ref.NodeID] = true
				}
			}
		}
		nodes := []Node{}
		for _, node := range out.Nodes {
			if contains(node.ClusterNames, clusterName) || referenced[node.ID] {
				nodes = append(nodes, node)
			}
		}
		out.Nodes = nodes
	}
	out.Summary = summarize(out.Nodes, out.Jobs, complete)
	for _, metric := range []string{"cpu", "rss", "io"} {
		list := []Job{}
		for _, j := range out.Jobs {
			if metricValue(j.Metrics, metric) != nil {
				list = append(list, j)
			}
		}
		sort.SliceStable(list, func(i, j int) bool {
			return *metricValue(list[i].Metrics, metric) > *metricValue(list[j].Metrics, metric)
		})
		if len(list) > 10 {
			list = list[:10]
		}
		out.Top[metric] = list
	}
	// 每个集群只保留最近一组条件，避免任意筛选值无限扩张缓存。
	s.snapshots[clusterName] = snapshotCache{at: s.now(), value: out, filter: filter}
	return cloneOverview(out), nil
}

// cloneOverview 保留内部目标路由；对外字段深拷贝避免过滤/并发读取共享缓存。
func cloneOverview(o Overview) Overview {
	b, _ := json.Marshal(o)
	var result Overview
	_ = json.Unmarshal(b, &result)
	for i := range result.Nodes {
		result.Nodes[i].endpoints = o.Nodes[i].endpoints
		result.Nodes[i].registrations = o.Nodes[i].registrations
		result.Nodes[i].registrationStatus = o.Nodes[i].registrationStatus
	}
	return result
}
func (s *Service) Node(ctx context.Context, id string, filter jobs.AdminJobFilter) (Node, []Job, error) {
	o, e := s.Overview(ctx, "", filter)
	if e != nil {
		return Node{}, nil, e
	}
	for _, n := range o.Nodes {
		if n.ID == id {
			s.observeNode(ctx, &n, false)
			n.Hardware = mergeHardware(n.Hardware, s.agentHardware(ctx, n))
			related := []Job{}
			for _, j := range o.Jobs {
				for _, r := range j.NodeRefs {
					if r.NodeID == id {
						related = append(related, j)
						break
					}
				}
			}
			return n, related, nil
		}
	}
	return Node{}, nil, fmt.Errorf("node is not registered")
}
func configured(n Node) map[string]map[string]any {
	result := map[string]map[string]any{}
	if n.Diagnostics.Collectors.Status != "ok" {
		return result
	}
	values, _ := n.Diagnostics.Collectors.Data["collectors"].([]any)
	for _, v := range values {
		m, ok := v.(map[string]any)
		if ok && m["scope"] == "job" {
			if name, ok := m["name"].(string); ok {
				result[name] = m
			}
		}
	}
	return result
}
func (s *Service) agentName(collector string) string {
	if s.deps.Config != nil && s.deps.Config.Registry != nil {
		return s.deps.Config.Registry.GetAgentName(collector)
	}
	return collector + "_collector"
}
func (s *Service) associate(o *Overview, samples []Sample) {
	byJob := map[string][]Sample{}
	for _, sample := range samples {
		key := identity(sample.ClusterName, sample.Tag, sample.JobID)
		byJob[key] = append(byJob[key], sample)
	}
	sourceComplete := map[string]bool{}
	for _, source := range o.Sources {
		if source.Tag == "samples" {
			sourceComplete[source.ClusterName] = source.Complete && source.Status == "ok"
		}
	}
	nodeStates := make(map[int][]string)
	for i := range o.Nodes {
		o.Nodes[i].RunningJobs = 0
		o.Nodes[i].LastSampleAt = nil
	}
	for ji := range o.Jobs {
		j := &o.Jobs[ji]
		j.NodeRefs = []NodeRef{}
		j.Metrics = Metrics{}
		j.BatchEligible = false
		submitted, parseErr := parseTime(j.SubmittedAt)
		for _, host := range j.Nodes {
			ni := hostIndex(o.Nodes, host)
			ref := NodeRef{Hostname: host, InScope: ni >= 0, Collectors: map[string]CollectorEvidence{}, Steps: []StepEvidence{}}
			if ni < 0 {
				j.NodeRefs = append(j.NodeRefs, ref)
				continue
			}
			n := &o.Nodes[ni]
			ref.NodeID = n.ID
			routed, namespaceOK := nodeForJob(*n, j.AdminJob)
			if namespaceOK && observationKey(routed) != observationKey(*n) {
				s.applyCached(&routed)
				s.enqueue(routed)
			}
			if !namespaceOK {
				routed = *n
				routed.registrationStatus = "unknown"
			}
			if j.Status == "RUNNING" {
				n.RunningJobs++
				j.BatchEligible = j.BatchEligible || namespaceOK
			}
			configuredCollectors := configured(routed)
			matches, ambiguous := matchingRegistrations(routed, j.AdminJob)
			registrations := map[string]map[string]bool{}
			stepIDs := map[string]bool{}
			for _, registration := range matches {
				step, ok := registrationStep(registration, j.AdminJob)
				if !ok {
					ambiguous = true
					continue
				}
				stepIDs[step] = true
				if registrations[step] == nil {
					registrations[step] = map[string]bool{}
				}
				for _, collector := range stringList(registration["CollectorNames"]) {
					registrations[step][collector] = true
				}
			}
			latest := map[string]map[string]Sample{}
			if parseErr == nil {
				for _, sample := range byJob[identity(j.ClusterName, j.Tag, j.JobID)] {
					if hostIndex(o.Nodes, sample.Host) != ni || sample.At.Before(submitted) || sample.At.After(s.now()) || (sample.Owner != "" && sample.Owner != j.Owner) {
						continue
					}
					if !contains(Collectors, sample.Collector) {
						continue
					}
					step := sample.Step
					if !strings.EqualFold(j.ClusterType, "slurm") {
						step = ""
					}
					stepIDs[step] = true
					if latest[step] == nil {
						latest[step] = map[string]Sample{}
					}
					prior, ok := latest[step][sample.Collector]
					if !ok || prior.At.Before(sample.At) {
						latest[step][sample.Collector] = sample
					}
				}
			}
			if len(stepIDs) == 0 {
				stepIDs[""] = true
			}
			ordered := make([]string, 0, len(stepIDs))
			for step := range stepIDs {
				ordered = append(ordered, step)
			}
			sort.Strings(ordered)
			for _, step := range ordered {
				stepEvidence := StepEvidence{StepID: step, Collectors: map[string]CollectorEvidence{}}
				unknownStep := strings.EqualFold(j.ClusterType, "slurm") && step == ""
				for _, collector := range Collectors {
					evidence := CollectorEvidence{Registration: "missing", SampleStatus: "unknown"}
					if sourceComplete[j.ClusterName] && !unknownStep {
						evidence.SampleStatus = "no_samples"
					}
					name := s.agentName(collector)
					if routed.registrationStatus != "ok" || ambiguous || unknownStep || !namespaceOK {
						evidence.Registration = "unknown"
					} else if registrations[step][name] {
						evidence.Registration = "registered"
					} else if routed.Diagnostics.Collectors.Status == "ok" && configuredCollectors[name] == nil {
						evidence.Registration = "unsupported"
					}
					if cfg := configuredCollectors[name]; cfg != nil {
						evidence.PeriodMS = number(cfg["period_ms"])
					}
					if sample, ok := latest[step][collector]; ok {
						if sample.PeriodMS > evidence.PeriodMS {
							evidence.PeriodMS = sample.PeriodMS
						}
						stamp := sample.At.UTC().Format(time.RFC3339Nano)
						evidence.LatestAt = stamp
						if n.LastSampleAt == nil || stamp > *n.LastSampleAt {
							n.LastSampleAt = &stamp
						}
						if !unknownStep {
							evidence.SampleStatus = "stale"
							if s.now().Sub(sample.At) <= freshness(evidence.PeriodMS) {
								evidence.SampleStatus = "fresh"
								addMetrics(&j.Metrics, sample.Metrics)
							}
						}
					}
					stepEvidence.Collectors[collector] = evidence
				}
				ref.Steps = append(ref.Steps, stepEvidence)
			}
			for _, collector := range Collectors {
				evidence := CollectorEvidence{}
				registrationStates, sampleStates := []string{}, []string{}
				for _, step := range ref.Steps {
					current := step.Collectors[collector]
					registrationStates = append(registrationStates, current.Registration)
					sampleStates = append(sampleStates, current.SampleStatus)
					if current.LatestAt > evidence.LatestAt {
						evidence.LatestAt = current.LatestAt
					}
					if current.PeriodMS > evidence.PeriodMS {
						evidence.PeriodMS = current.PeriodMS
					}
				}
				evidence.Registration = combineEvidenceStatuses(registrationStates)
				evidence.SampleStatus = combineEvidenceStatuses(sampleStates)
				ref.Collectors[collector] = evidence
				if evidence.Registration != "unsupported" {
					nodeStates[ni] = append(nodeStates[ni], evidence.SampleStatus)
				}
			}
			j.NodeRefs = append(j.NodeRefs, ref)
		}
	}
	for i := range o.Nodes {
		o.Nodes[i].CollectionStatus = combineEvidenceStatuses(nodeStates[i])
	}
}

func combineEvidenceStatuses(values []string) string {
	if len(values) == 0 {
		return "unknown"
	}
	first := values[0]
	same := true
	for _, value := range values {
		if value == "unknown" {
			return "unknown"
		}
		if value != first {
			same = false
		}
	}
	if same {
		return first
	}
	return "partial"
}

func freshness(periodMS float64) time.Duration {
	d := time.Duration(periodMS*3) * time.Millisecond
	if d < time.Minute {
		return time.Minute
	}
	return d
}
func addMetrics(a *Metrics, b Metrics) {
	addFloat(&a.CPUCores, b.CPUCores)
	addFloat(&a.RSSBytes, b.RSSBytes)
	addFloat(&a.IOBytesPerSecond, b.IOBytesPerSecond)
}
func addFloat(a **float64, b *float64) {
	if b == nil {
		return
	}
	if *a == nil {
		v := *b
		*a = &v
	} else {
		**a += *b
	}
}
func addInt(a **int64, b *int64) {
	if b == nil {
		return
	}
	if *a == nil {
		v := *b
		*a = &v
	} else {
		**a += *b
	}
}
func metricValue(m Metrics, key string) *float64 {
	switch key {
	case "cpu":
		return m.CPUCores
	case "rss":
		return m.RSSBytes
	default:
		return m.IOBytesPerSecond
	}
}
func number(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}
func stringList(v any) []string {
	out := []string{}
	switch a := v.(type) {
	case []string:
		return a
	case []any:
		for _, x := range a {
			if str, ok := x.(string); ok {
				out = append(out, str)
			}
		}
	}
	return out
}
func summarize(nodes []Node, list []Job, complete bool) Summary {
	v := Summary{RegisteredNodes: len(nodes), StatusCounts: map[string]int{}, CPUModels: map[string]int{}, GPUModels: map[string]int{}, JobStatusCounts: map[string]int{}, UserCounts: map[string]int{}, CoverageComplete: complete}
	for _, n := range nodes {
		h := n.Hardware
		v.StatusCounts[n.Status]++
		if h.CPUModel != "" {
			v.CPUModels[h.CPUModel]++
		}
		if h.CPUModel != "" && (h.MemoryBytes != nil || h.SystemMemoryBytes != nil) {
			v.ConfigKnownNodes++
		}
		addInt(&v.PhysicalCores, h.PhysicalCores)
		addInt(&v.Threads, h.Threads)
		addInt(&v.MemoryBytes, h.MemoryBytes)
		addInt(&v.SystemMemoryBytes, h.SystemMemoryBytes)
		if h.GPUs != nil {
			total := int64(0)
			for _, g := range h.GPUs {
				total += g.Count
				v.GPUModels[g.Model] += int(g.Count)
			}
			addInt(&v.GPUCount, &total)
		}
	}
	for _, j := range list {
		v.JobStatusCounts[j.Status]++
		v.UserCounts[j.Owner]++
		if j.Status != "RUNNING" {
			continue
		}
		for _, r := range j.NodeRefs {
			if !r.InScope {
				continue
			}
			v.InScopeInstances++
			for _, c := range r.Collectors {
				if c.SampleStatus == "fresh" {
					v.SampledInstances++
					break
				}
			}
		}
	}
	return v
}

// matchingRegistrations 仅以原生 ID 和已确认的命名空间关联，内部数值 ID 不参与全局身份。
func matchingRegistrations(n Node, j jobs.AdminJob) ([]map[string]any, bool) {
	out := []map[string]any{}
	ambiguous := false
	for _, r := range n.registrations {
		if number(r["JobID"]) == 0 {
			continue
		}
		native, _ := r["NativeJobID"].(string)
		sub, _ := r["sub_attr"].(map[string]any)
		if native == "" && sub != nil {
			if j.ClusterType == "condor" {
				native = fmt.Sprintf("%.0f.%.0f", number(sub["cluster_id"]), number(sub["proc_id"]))
			} else {
				native = fmt.Sprintf("%.0f", number(sub["job_id"]))
			}
		}
		if native != j.JobID && !(j.ClusterType == "slurm" && strings.SplitN(native, ".", 2)[0] == j.JobID) {
			continue
		}
		tag, _ := r["clusterTag"].(string)
		if tag == "" && sub != nil {
			tag, _ = sub["scheduler_name"].(string)
			if j.ClusterType == "slurm" {
				tag, _ = sub["cluster_name"].(string)
			}
		}
		owner, _ := sub["owner"].(string)
		if j.ClusterType == "slurm" {
			owner, _ = sub["user"].(string)
		}
		if tag == "" {
			ambiguous = true
			continue
		}
		if tag != j.Tag {
			continue
		}
		if clusterName, ok := r["cluster_name"].(string); ok && clusterName != "" && clusterName != j.ClusterName {
			continue
		}
		if owner != "" && owner != j.Owner {
			ambiguous = true
			continue
		}
		if _, ok := registrationStep(r, j); !ok {
			ambiguous = true
			continue
		}
		out = append(out, r)
	}
	return out, ambiguous
}

// registrationStep 保留 Slurm 显式步骤身份；缺字段不能默认为步骤零。
func registrationStep(r map[string]any, j jobs.AdminJob) (string, bool) {
	if !strings.EqualFold(j.ClusterType, "slurm") {
		return "", true
	}
	sub, _ := r["sub_attr"].(map[string]any)
	value, exists := sub["step_id"]
	if !exists {
		return "", false
	}
	step := positive(value)
	if step == nil || *step != math.Trunc(*step) || *step > 4294967295 {
		return "", false
	}
	return strconv.FormatFloat(*step, 'f', 0, 64), true
}
