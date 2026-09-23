package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joblens/tap/internal/store"
	"github.com/joblens/tap/internal/viz/jobs"
)

type JobRequest struct {
	Tag         string `json:"tag"`
	JobID       string `json:"job_id"`
	SubmittedAt string `json:"submitted_at"`
}
type BatchRequest struct {
	ClusterName    string       `json:"cluster_name"`
	Jobs           []JobRequest `json:"jobs"`
	IdempotencyKey string       `json:"idempotency_key"`
}
type BatchItem struct {
	JobID        string             `json:"job_id"`
	ClusterType  string             `json:"cluster_type,omitempty"`
	Tag          string             `json:"tag"`
	SubmittedAt  string             `json:"submitted_at"`
	Owner        string             `json:"owner"`
	Hostname     string             `json:"hostname"`
	NodeID       string             `json:"node_id,omitempty"`
	StepID       string             `json:"step_id,omitempty"`
	Slot         string             `json:"slot,omitempty"`
	Collectors   []string           `json:"collectors"`
	Periods      map[string]float64 `json:"periods_ms,omitempty"`
	Status       string             `json:"status"`
	Message      string             `json:"message"`
	RegisteredAt string             `json:"registered_at,omitempty"`
	SampledAt    string             `json:"sampled_at,omitempty"`
	Deadline     string             `json:"deadline,omitempty"`
}
type Batch struct {
	ID          string      `json:"id"`
	ClusterName string      `json:"cluster_name"`
	Actor       string      `json:"actor"`
	CreatedAt   string      `json:"created_at"`
	UpdatedAt   string      `json:"updated_at"`
	Status      string      `json:"status"`
	Items       []BatchItem `json:"items"`
}
type BatchPreview struct {
	ClusterName string      `json:"cluster_name"`
	Items       []BatchItem `json:"items"`
}

func (s *Service) validateJob(ctx context.Context, cluster string, r JobRequest) (jobs.AdminJob, error) {
	if s.deps.Lookup == nil {
		return jobs.AdminJob{}, fmt.Errorf("无法查询权威调度数据")
	}
	j, e := s.deps.Lookup(ctx, cluster, r.Tag, r.JobID)
	if e != nil {
		return j, e
	}
	requested, e1 := parseTime(r.SubmittedAt)
	observed, e2 := parseTime(j.SubmittedAt)
	if j.JobID != r.JobID || j.Tag != r.Tag || j.ClusterName != cluster || j.Owner == "" || j.Status != "RUNNING" || e1 != nil || e2 != nil || !requested.Equal(observed) || observed.After(s.now()) {
		return j, fmt.Errorf("作业 %s 已不再是所选的运行实例，请刷新后重试", r.JobID)
	}
	return j, nil
}
func validateBatchRequest(r BatchRequest) error {
	if r.ClusterName == "" || len(r.Jobs) == 0 || len(r.Jobs) > 50 {
		return fmt.Errorf("请在一个集群内选择 1 至 50 个运行作业")
	}
	seen := map[string]bool{}
	for _, j := range r.Jobs {
		key := identity(j.Tag, j.JobID)
		if j.Tag == "" || j.JobID == "" || j.SubmittedAt == "" || seen[key] {
			return fmt.Errorf("作业选择无效或重复")
		}
		seen[key] = true
	}
	return nil
}
func (s *Service) Preview(ctx context.Context, r BatchRequest) (BatchPreview, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	result := BatchPreview{ClusterName: r.ClusterName, Items: []BatchItem{}}
	if e := validateBatchRequest(r); e != nil {
		return result, e
	}
	validated := make([]jobs.AdminJob, len(r.Jobs))
	errors := make([]error, len(r.Jobs))
	s.preflightReads(ctx, len(r.Jobs), func(i int) { validated[i], errors[i] = s.validateJob(ctx, r.ClusterName, r.Jobs[i]) })
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	for _, err := range errors {
		if err != nil {
			return result, err
		}
	}
	services, e := s.listServices(ctx)
	if e != nil {
		return result, e
	}
	nodes := s.registryNodes(services)
	// 同一批次先收集不同 Agent，再做一次观测；作业数量不乘以诊断 HTTP 次数。
	indexes := map[string]int{}
	observed := []Node{}
	for _, j := range validated {
		for _, host := range j.Nodes {
			ni := hostIndex(nodes, host)
			if ni < 0 {
				continue
			}
			n, ok := nodeForJob(nodes[ni], j)
			if !ok {
				continue
			}
			key := observationKey(n)
			if _, exists := indexes[key]; !exists {
				indexes[key] = len(observed)
				observed = append(observed, n)
			}
		}
	}
	s.preflightReads(ctx, len(observed), func(i int) { s.observeNode(ctx, &observed[i], true) })
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	for _, j := range validated {
		if len(j.Nodes) == 0 {
			result.Items = append(result.Items, BatchItem{JobID: j.JobID, Tag: j.Tag, SubmittedAt: j.SubmittedAt, Owner: j.Owner, Collectors: []string{}, Status: "out_of_scope", Message: "调度器未提供执行节点"})
			continue
		}
		for _, host := range j.Nodes {
			item := BatchItem{JobID: j.JobID, Tag: j.Tag, SubmittedAt: j.SubmittedAt, Owner: j.Owner, Hostname: host, Slot: j.Slot, Collectors: []string{}}
			ni := hostIndex(nodes, host)
			if ni < 0 {
				item.Status = "out_of_scope"
				item.Message = "执行节点不在已注册 Agent 的采集范围内"
			} else {
				n, ok := nodeForJob(nodes[ni], j)
				if !ok {
					item.NodeID = nodes[ni].ID
					item.Status = "unknown"
					item.Message = "无法确认该 Agent 对应的集群和 tag，不下发采集"
					result.Items = append(result.Items, item)
					continue
				}
				n = observed[indexes[observationKey(n)]]
				steps := []string{""}
				if j.ClusterType == "slurm" {
					steps = []string{}
					matches, _ := matchingRegistrations(n, j)
					for _, r := range matches {
						if step, known := registrationStep(r, j); known {
							steps = appendUnique(steps, step)
						}
					}
					if len(steps) == 0 {
						steps = []string{"0"}
					}
					sort.Strings(steps)
				}
				for _, step := range steps {
					item.StepID = step
					result.Items = append(result.Items, s.preflightItem(n, j, item))
				}
				continue
			}
			result.Items = append(result.Items, item)
		}
	}
	return result, nil
}

func (s *Service) preflightReads(ctx context.Context, count int, read func(int)) {
	queue := make(chan int, count)
	for i := 0; i < count; i++ {
		queue <- i
	}
	close(queue)
	var wg sync.WaitGroup
	for worker := 0; worker < 4 && worker < count; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				select {
				case s.preflightSlots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				read(i)
				<-s.preflightSlots
				if ctx.Err() != nil {
					return
				}
			}
		}()
	}
	wg.Wait()
}
func (s *Service) preflightItem(n Node, j jobs.AdminJob, item BatchItem) BatchItem {
	item.NodeID = n.ID
	item.Hostname = n.Hostname
	item.ClusterType = j.ClusterType
	// 每次观测独立构造派生状态，防止把预览时的登记沿用到实际下发。
	item.Collectors = []string{}
	item.Periods = map[string]float64{}
	item.RegisteredAt, item.SampledAt, item.Deadline = "", "", ""
	if n.registrationStatus != "ok" {
		item.Status = "unknown"
		item.Message = "无法确认当前 Agent 的作业登记"
		return item
	}
	if n.Diagnostics.Collectors.Status != "ok" {
		item.Status = "unsupported"
		item.Message = "该 Agent 不支持采集能力诊断或暂不可达，不下发登记"
		return item
	}
	configuredCollectors := configured(n)
	wait := 15 * time.Minute
	for _, c := range Collectors {
		if cfg := configuredCollectors[s.agentName(c)]; cfg != nil && number(cfg["period_ms"]) > 0 {
			item.Collectors = append(item.Collectors, c)
			item.Periods[c] = number(cfg["period_ms"])
			if d := freshness(number(cfg["period_ms"])); d > wait {
				wait = d
			}
		}
	}
	if len(item.Collectors) == 0 {
		item.Status = "unsupported"
		item.Message = "Agent 未配置 Spectra 支持的作业级采集器"
		return item
	}
	matches, ambiguous := matchingRegistrations(n, j)
	if j.ClusterType == "slurm" {
		if item.StepID == "" {
			item.StepID = "0"
		}
		selected := []map[string]any{}
		for _, r := range matches {
			step, known := registrationStep(r, j)
			if !known {
				ambiguous = true
				continue
			}
			if step == item.StepID {
				selected = append(selected, r)
			}
		}
		// 现有 Trigger 新建登记使用作业 PID 全集及 step 0；不能推测或重建其他 step。
		if len(selected) == 0 && (len(matches) > 0 || item.StepID != "0") {
			ambiguous = true
		}
		matches = selected
	}
	if ambiguous {
		item.Status = "unknown"
		item.Message = "已有登记的作业身份、命名空间或 Slurm step 不明确"
		return item
	}
	for _, registration := range matches {
		registered := stringList(registration["CollectorNames"])
		for _, c := range item.Collectors {
			if !contains(registered, s.agentName(c)) {
				item.Status = "config_mismatch"
				item.Message = "已有登记缺少所需采集器，保留配置差异，不自动删除或扩展"
				return item
			}
		}
	}
	item.Deadline = s.now().Add(wait).UTC().Format(time.RFC3339Nano)
	item.Status = "ready"
	if len(matches) > 0 {
		item.Message = "已有登记满足采集器要求；提交后检查新样本"
		item.RegisteredAt = s.now().UTC().Format(time.RFC3339Nano)
	} else {
		item.Message = "将登记该节点已配置且 Spectra 支持的采集器"
	}
	return item
}
func requestHash(r BatchRequest) string {
	refs := append([]JobRequest{}, r.Jobs...)
	sort.Slice(refs, func(i, j int) bool {
		a, b := refs[i], refs[j]
		if a.Tag != b.Tag {
			return a.Tag < b.Tag
		}
		return a.JobID < b.JobID
	})
	b, _ := json.Marshal(struct {
		Cluster string
		Jobs    []JobRequest
	}{r.ClusterName, refs})
	return identity(string(b))
}
func decodeBatch(r store.AdminBatchRecord) (Batch, error) {
	var b Batch
	e := json.Unmarshal(r.Payload, &b)
	return b, e
}
func (s *Service) CreateBatch(ctx context.Context, actor string, r BatchRequest) (Batch, error) {
	if s.deps.Store == nil {
		return Batch{}, fmt.Errorf("批次存储不可用")
	}
	if actor == "" || len(r.IdempotencyKey) < 8 || len(r.IdempotencyKey) > 128 {
		return Batch{}, fmt.Errorf("需提供 8 至 128 字符的幂等键")
	}
	if e := validateBatchRequest(r); e != nil {
		return Batch{}, e
	}
	s.ensureWorkers()
	if s.batchStartupErr != nil {
		return Batch{}, s.batchStartupErr
	}
	hash := requestHash(r)
	existing, e := s.deps.Store.FindAdminBatchByKey(ctx, actor, r.IdempotencyKey)
	if e != nil {
		return Batch{}, e
	}
	if existing != nil {
		if existing.RequestHash != hash {
			return Batch{}, store.ErrAdminBatchConflict
		}
		return decodeBatch(*existing)
	}
	preview, e := s.Preview(ctx, r)
	if e != nil {
		return Batch{}, e
	}
	raw := make([]byte, 16)
	if _, e = rand.Read(raw); e != nil {
		return Batch{}, e
	}
	b := Batch{ID: hex.EncodeToString(raw), Actor: actor, ClusterName: r.ClusterName, CreatedAt: s.now().UTC().Format(time.RFC3339Nano), UpdatedAt: s.now().UTC().Format(time.RFC3339Nano), Status: "queued", Items: preview.Items}
	for i := range b.Items {
		if b.Items[i].Status == "ready" {
			b.Items[i].Status = "queued"
		}
	}
	payload, _ := json.Marshal(b)
	record, created, e := s.deps.Store.CreateAdminBatch(ctx, store.AdminBatchRecord{ID: b.ID, Actor: actor, IdempotencyKey: r.IdempotencyKey, RequestHash: hash, ClusterName: r.ClusterName, Status: b.Status, CreatedAt: s.now(), UpdatedAt: s.now(), Payload: payload})
	if e != nil {
		return Batch{}, e
	}
	if !created {
		return decodeBatch(record)
	}
	select {
	case s.batchQueue <- b.ID:
	default:
		for i := range b.Items {
			if b.Items[i].Status == "queued" {
				b.Items[i].Status = "interrupted"
				b.Items[i].Message = "执行队列已满，未下发登记请求"
			}
		}
		b.Status = "interrupted"
		if e = s.saveBatch(ctx, b); e != nil {
			return Batch{}, e
		}
	}
	return b, nil
}
func (s *Service) GetBatch(ctx context.Context, id string) (Batch, error) {
	if s.deps.Store == nil {
		return Batch{}, fmt.Errorf("批次存储不可用")
	}
	s.ensureWorkers()
	r, e := s.deps.Store.GetAdminBatch(ctx, id)
	if e != nil {
		return Batch{}, e
	}
	if r == nil {
		return Batch{}, fmt.Errorf("批次不存在")
	}
	return decodeBatch(*r)
}
func (s *Service) ListBatches(ctx context.Context) ([]Batch, error) {
	if s.deps.Store == nil {
		return nil, fmt.Errorf("批次存储不可用")
	}
	s.ensureWorkers()
	rows, e := s.deps.Store.ListAdminBatches(ctx, 100)
	if e != nil {
		return nil, e
	}
	out := []Batch{}
	for _, r := range rows {
		b, e := decodeBatch(r)
		if e != nil {
			return nil, e
		}
		out = append(out, b)
	}
	return out, nil
}
func (s *Service) saveBatch(ctx context.Context, b Batch) error {
	b.UpdatedAt = s.now().UTC().Format(time.RFC3339Nano)
	payload, e := json.Marshal(b)
	if e != nil {
		return e
	}
	return s.deps.Store.UpdateAdminBatch(ctx, store.AdminBatchRecord{ID: b.ID, Status: b.Status, UpdatedAt: s.now(), Payload: payload})
}
func (s *Service) startBatchWorkers() {
	if s.deps.Store == nil {
		return
	}
	// 重启只恢复观测：未确认的下发不可自动重放。
	s.batchStartupErr = s.visitActiveBatches(s.ctx, func(b Batch) error {
		for i := range b.Items {
			item := &b.Items[i]
			if item.Status == "queued" || item.Status == "dispatching" || item.Status == "ready" {
				item.Status = "interrupted"
				item.Message = "服务已重启，未重发登记；再次提交前将重新核对作业和已有登记"
			}
		}
		b.Status = batchStatus(b)
		return s.saveBatch(s.ctx, b)
	})
	if s.batchStartupErr != nil {
		log.Printf("admin: batch recovery failed: %v", s.batchStartupErr)
		return
	}
	for i := 0; i < 2; i++ {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for {
				select {
				case <-s.ctx.Done():
					return
				case id := <-s.batchQueue:
					s.executeBatch(id)
				}
			}
		}()
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				s.observeBatches()
			}
		}
	}()
}
func (s *Service) executeBatch(id string) {
	b, e := s.GetBatch(s.ctx, id)
	if e != nil {
		return
	}
	b.Status = "running"
	if s.saveBatch(s.ctx, b) != nil {
		return
	}
	queue := make(chan int, len(b.Items))
	for i := range b.Items {
		if b.Items[i].Status == "queued" {
			queue <- i
		}
	}
	close(queue)
	runCtx, stop := context.WithCancel(s.ctx)
	defer stop()
	var mu sync.Mutex
	var wg sync.WaitGroup
	// 批内也并行不同节点；共享槽限制所有批次合计最多两路下发。
	for worker := 0; worker < 2; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				select {
				case s.dispatchSlots <- struct{}{}:
				case <-runCtx.Done():
					return
				}
				mu.Lock()
				if runCtx.Err() != nil {
					mu.Unlock()
					<-s.dispatchSlots
					return
				}
				b.Items[i].Status = "dispatching"
				err := s.saveBatch(runCtx, b)
				item := b.Items[i]
				mu.Unlock()
				if err != nil {
					log.Printf("admin: recording dispatch %s: %v", b.ID, err)
					stop()
					<-s.dispatchSlots
					return
				}
				ctx, cancel := context.WithTimeout(runCtx, 40*time.Second)
				item = s.dispatchItem(ctx, b.ClusterName, item)
				cancel()
				mu.Lock()
				b.Items[i] = item
				err = s.saveBatch(runCtx, b)
				mu.Unlock()
				<-s.dispatchSlots
				if err != nil {
					log.Printf("admin: recording outcome %s: %v", b.ID, err)
					stop()
					return
				}
			}
		}()
	}
	wg.Wait()
	if runCtx.Err() != nil {
		return
	}
	b.Status = batchStatus(b)
	if err := s.saveBatch(s.ctx, b); err != nil {
		log.Printf("admin: saving batch %s: %v", b.ID, err)
	}
}
func batchStatus(b Batch) string {
	interrupted := false
	waiting := false
	for _, i := range b.Items {
		switch i.Status {
		case "queued", "dispatching":
			return "running"
		case "waiting_samples":
			waiting = true
		case "interrupted":
			interrupted = true
		}
	}
	if waiting {
		return "waiting_samples"
	}
	if interrupted {
		return "interrupted"
	}
	return "completed"
}
func (s *Service) dispatchItem(ctx context.Context, cluster string, item BatchItem) BatchItem {
	fail := func(state, message string) BatchItem { item.Status = state; item.Message = message; return item }
	j, e := s.validateJob(ctx, cluster, JobRequest{Tag: item.Tag, JobID: item.JobID, SubmittedAt: item.SubmittedAt})
	if e != nil {
		return fail("failed", e.Error())
	}
	if j.Owner != item.Owner || j.Slot != item.Slot {
		return fail("failed", "作业归属或执行 slot 已变化，请刷新后重试")
	}
	services, e := s.listServices(ctx)
	if e != nil {
		return fail("unknown", e.Error())
	}
	nodes := s.registryNodes(services)
	index := hostIndex(nodes, item.Hostname)
	if index < 0 {
		return fail("out_of_scope", "Agent 已不在注册中心内")
	}
	stillAssigned := false
	for _, host := range j.Nodes {
		if hostIndex(nodes, host) == index {
			stillAssigned = true
		}
	}
	if !stillAssigned {
		return fail("failed", "作业已迁移至其他执行节点，请刷新后重试")
	}
	n, known := nodeForJob(nodes[index], j)
	if !known {
		return fail("unknown", "无法确认 Agent 的集群和 tag，不下发采集")
	}
	lock := s.nodeLock(n.ID)
	if !lock.LockContext(ctx) {
		return fail("unknown", "等待节点执行锁超时，未下发登记")
	}
	defer lock.Unlock()
	s.observeNodeLocked(ctx, &n, true)
	next := s.preflightItem(n, j, item)
	if next.Status != "ready" {
		return next
	}
	if !sameCollectors(item.Collectors, next.Collectors) {
		return fail("config_mismatch", "排队期间采集器配置已变化，请重新预检")
	}
	item = next
	// 在节点锁内、慢速能力探测之后再查一次，阻止 slot 复用或排队期间作业迁移。
	latest, e := s.validateJob(ctx, cluster, JobRequest{Tag: item.Tag, JobID: item.JobID, SubmittedAt: item.SubmittedAt})
	if e != nil {
		return fail("failed", e.Error())
	}
	assigned := false
	for _, host := range latest.Nodes {
		if hostIndex(nodes, host) == index {
			assigned = true
		}
	}
	if !assigned || latest.Owner != item.Owner || latest.Slot != item.Slot {
		return fail("failed", "作业归属、执行节点或 slot 在预检期间变化，请刷新后重试")
	}
	j = latest
	if item.RegisteredAt != "" {
		return fail("waiting_samples", "登记已满足，等待该节点和 step 的各采集器产生新样本")
	}
	payload, e := s.collectionPayload(j, item.Collectors)
	if e != nil {
		return fail("failed", e.Error())
	}
	var response map[string]any
	_, e = s.request(ctx, http.MethodPost, serviceURL(n, "/joblens/"+j.ClusterType+"_job"), payload, &response)
	if e != nil || (response["status"] != "ok" && response["status"] != "success") {
		// 超时和重复添加竞态都必须重新读登记；不重试 add。
		checkCtx, cancel := context.WithTimeout(s.ctx, 25*time.Second)
		s.observeNodeLocked(checkCtx, &n, true)
		cancel()
		rechecked := s.preflightItem(n, j, item)
		if rechecked.Status == "ready" && rechecked.RegisteredAt != "" && sameCollectors(item.Collectors, rechecked.Collectors) {
			item = rechecked
			return fail("waiting_samples", "响应不确定后已核实登记满足，继续等待新样本")
		}
		return fail("unknown", "登记响应未确认；未重试下发，再次提交前需核对登记")
	}
	item.RegisteredAt = s.now().UTC().Format(time.RFC3339Nano)
	return fail("waiting_samples", "登记请求已接受，等待该节点和 step 的各采集器产生新样本")
}

func sameCollectors(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, c := range a {
		if !contains(b, c) {
			return false
		}
	}
	return true
}

// visitActiveBatches 与 UI 历史分页独立；游标不受前页状态更新影响。
func (s *Service) visitActiveBatches(ctx context.Context, visit func(Batch) error) error {
	after := ""
	for {
		rows, err := s.deps.Store.ListActiveAdminBatches(ctx, after, 200)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, r := range rows {
			b, err := decodeBatch(r)
			if err != nil {
				return err
			}
			if err = visit(b); err != nil {
				return err
			}
		}
		after = rows[len(rows)-1].ID
	}
}
func (s *Service) collectionPayload(j jobs.AdminJob, collectors []string) (map[string]any, error) {
	names := []string{}
	for _, c := range collectors {
		names = append(names, s.agentName(c))
	}
	body := map[string]any{"opt": "add", "Lens": names}
	switch j.ClusterType {
	case "condor":
		parts := strings.Split(j.JobID, ".")
		if len(parts) != 2 || j.Slot == "" {
			return nil, fmt.Errorf("无法确认 Condor 作业身份或执行 slot")
		}
		cid, e := strconv.ParseUint(parts[0], 10, 64)
		if e != nil {
			return nil, e
		}
		pid, e := strconv.ParseUint(parts[1], 10, 64)
		if e != nil {
			return nil, e
		}
		// 核心 json2JobOpt 以 uint32 读取节点内键；命名空间哈希必须在该范围内。
		internal, _ := strconv.ParseUint(identity(j.ClusterName, j.Tag, j.JobID, j.SubmittedAt)[:8], 16, 32)
		if internal == 0 {
			internal = 1
		}
		body["JobID"] = internal
		body["slot"] = j.Slot
		body["sub_attr"] = map[string]any{"cluster_id": cid, "proc_id": pid, "owner": j.Owner}
	case "slurm":
		parts := strings.Split(j.JobID, ".")
		jid, e := strconv.ParseUint(parts[0], 10, 64)
		if e != nil || jid == 0 {
			return nil, fmt.Errorf("Slurm 作业 ID 无效")
		}
		step := uint64(0)
		if len(parts) > 1 {
			step, e = strconv.ParseUint(parts[1], 10, 32)
			if e != nil {
				return nil, e
			}
		}
		body["JobID"] = jid
		body["sub_attr"] = map[string]any{"job_id": jid, "step_id": step, "user": j.Owner}
	default:
		return nil, fmt.Errorf("不支持该调度器类型")
	}
	return body, nil
}

// observeBatches 按集群合并活动批次的 ES 读取；作业离开调度队列后仍可确认到达样本。
func (s *Service) observeBatches() {
	batches := []Batch{}
	jobsByCluster := map[string]map[string]jobs.AdminJob{}
	err := s.visitActiveBatches(s.ctx, func(b Batch) error {
		if b.Status != "waiting_samples" {
			return nil
		}
		batches = append(batches, b)
		if jobsByCluster[b.ClusterName] == nil {
			jobsByCluster[b.ClusterName] = map[string]jobs.AdminJob{}
		}
		for _, item := range b.Items {
			if item.Status != "waiting_samples" {
				continue
			}
			job := jobs.AdminJob{ClusterName: b.ClusterName, ClusterType: item.ClusterType, Tag: item.Tag, JobID: item.JobID, SubmittedAt: item.SubmittedAt, Owner: item.Owner, Status: "RUNNING"}
			key := jobKey(job)
			previous := jobsByCluster[b.ClusterName][key]
			job.Nodes = appendUnique(previous.Nodes, item.Hostname)
			jobsByCluster[b.ClusterName][key] = job
		}
		return nil
	})
	if err != nil {
		log.Printf("admin: reading active batches: %v", err)
		return
	}
	samplesByCluster := map[string][]Sample{}
	sourceErrors := map[string]error{}
	for cluster, byKey := range jobsByCluster {
		if s.deps.ReadSamples == nil {
			sourceErrors[cluster] = fmt.Errorf("sample reader unavailable")
			continue
		}
		list := make([]jobs.AdminJob, 0, len(byKey))
		for _, j := range byKey {
			list = append(list, j)
		}
		sort.Slice(list, func(i, j int) bool { return jobKey(list[i]) < jobKey(list[j]) })
		ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
		samplesByCluster[cluster], sourceErrors[cluster] = s.deps.ReadSamples(ctx, cluster, list, s.now())
		cancel()
	}
	for _, b := range batches {
		changed := false
		hosts := []Node{}
		for _, j := range jobsByCluster[b.ClusterName] {
			for _, host := range j.Nodes {
				if hostIndex(hosts, host) < 0 {
					hosts = append(hosts, Node{Hostname: NormalizeHost(host)})
				}
			}
		}
		for i := range b.Items {
			item := &b.Items[i]
			if item.Status != "waiting_samples" {
				continue
			}
			since, parseErr := parseTime(item.RegisteredAt)
			confirmed := map[string]time.Time{}
			for _, sample := range samplesByCluster[b.ClusterName] {
				if parseErr != nil || sample.Tag != item.Tag || sample.JobID != item.JobID || sample.ClusterName != b.ClusterName || (sample.Owner != "" && sample.Owner != item.Owner) || !sample.At.After(since) || sample.At.After(s.now()) {
					continue
				}
				target := hostIndex(hosts, item.Hostname)
				if target < 0 || hostIndex(hosts, sample.Host) != target {
					continue
				}
				if item.ClusterType == "slurm" && sample.Step != item.StepID {
					continue
				}
				period := item.Periods[sample.Collector]
				if sample.PeriodMS > period {
					period = sample.PeriodMS
				}
				if s.now().Sub(sample.At) > freshness(period) {
					continue
				}
				if sample.At.After(confirmed[sample.Collector]) {
					confirmed[sample.Collector] = sample.At
				}
			}
			ready := len(item.Collectors) > 0
			var latest time.Time
			for _, c := range item.Collectors {
				if confirmed[c].IsZero() {
					ready = false
				}
				if confirmed[c].After(latest) {
					latest = confirmed[c]
				}
			}
			if ready {
				item.Status = "sampled"
				item.SampledAt = latest.UTC().Format(time.RFC3339Nano)
				item.Message = "已观察到该节点和 step 所需采集器的新样本"
				changed = true
				continue
			}
			deadline, _ := parseTime(item.Deadline)
			if !deadline.IsZero() && !s.now().Before(deadline) {
				item.Status = "no_samples"
				item.Message = "观察窗口已结束，尚未观察到所有所需采集器的新样本"
				if sourceErrors[b.ClusterName] != nil {
					item.Status = "unknown"
					item.Message = "观察窗口已结束，但样本数据源不完整，无法确认采集结果"
				}
				changed = true
			}
		}
		if changed {
			b.Status = batchStatus(b)
			if err := s.saveBatch(s.ctx, b); err != nil {
				log.Printf("admin: saving observed batch %s: %v", b.ID, err)
			}
		}
	}
}
