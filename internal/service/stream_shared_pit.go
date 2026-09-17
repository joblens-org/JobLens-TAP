package service

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/repository"
)

// BranchSpec POC 分支描述（正式版将由 detail.BranchPlan 供数）。
type BranchSpec struct {
	BranchID  string
	Collector string
	Job       string
	Fields    []string
	From, To  string
	PageSize  int
}

type sharedPITBranch struct {
	spec        BranchSpec
	plan        *rawQueryPlan
	pageSize    int
	searchAfter []any
	done        bool
}

// SharedPITPager 同一 cluster 多分支共享一个 PIT 的顺序分页器。
// mode: "single-pit"（Task 1 验证 OK）| "per-collector-pit"（fallback）。
type SharedPITPager struct {
	q        *QueryService
	client   *repository.ESClient
	mode     string
	pitID    string
	branches []*sharedPITBranch
	pitOpens int
	pages    int
	closed   bool
	mu       sync.Mutex
}

// Stats 返回 PIT 建立次数与分页 search 次数。
func (p *SharedPITPager) Stats() (pitOpens, pages int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pitOpens, p.pages
}

func (s *QueryService) OpenSharedPIT(ctx context.Context, clusterRef string, specs []BranchSpec) (*SharedPITPager, error) {
	if len(specs) == 0 {
		return nil, fmt.Errorf("no branches")
	}
	p := &SharedPITPager{q: s, mode: "single-pit"}
	var allIndices []string
	for i := range specs {
		spec := specs[i]
		rawReq := &model.RawQueryRequest{
			Cluster:   clusterRef,
			Job:       spec.Job,
			Collector: spec.Collector,
			Fields:    joinFields(spec.Fields),
			From:      spec.From,
			To:        spec.To,
			Size:      s.cfg.StreamPageSize,
		}
		plan, client, err := s.buildRawPlan(ctx, clusterRef, rawReq)
		if err != nil {
			return nil, fmt.Errorf("branch %s: %w", spec.BranchID, err)
		}
		p.client = client
		if plan.empty {
			continue
		}
		pageSize := spec.PageSize
		if pageSize <= 0 {
			pageSize = s.cfg.Registry.GetStreamPageSize(spec.Collector)
		}
		if pageSize <= 0 {
			pageSize = s.cfg.StreamPageSize
		}
		allIndices = append(allIndices, plan.indices...)
		p.branches = append(p.branches, &sharedPITBranch{spec: spec, plan: plan, pageSize: pageSize})
	}
	if p.client == nil || len(p.branches) == 0 {
		return nil, fmt.Errorf("no data branches")
	}
	qctx, cancel := s.queryCtx(ctx)
	defer cancel()
	pitID, err := p.client.OpenPIT(qctx, dedupeStrings(allIndices), "", s.cfg.StreamPITKeepAlive)
	if err != nil {
		return nil, err
	}
	p.pitID = pitID
	p.pitOpens = 1
	return p, nil
}

func (p *SharedPITPager) Next(ctx context.Context) (string, []model.Record, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", nil, io.EOF
	}
	for _, b := range p.branches {
		if b.done {
			continue
		}
		recs, err := p.fetchBranchPage(ctx, b)
		if err != nil {
			return "", nil, err
		}
		if len(recs) < b.pageSize {
			b.done = true
		}
		if len(recs) == 0 {
			continue
		}
		return b.spec.BranchID, recs, nil
	}
	return "", nil, io.EOF
}

func (p *SharedPITPager) fetchBranchPage(ctx context.Context, b *sharedPITBranch) ([]model.Record, error) {
	rawReq := &model.RawQueryRequest{
		Cluster:   b.plan.clusterName,
		Job:       b.spec.Job,
		Collector: b.spec.Collector,
		Fields:    joinFields(b.spec.Fields),
		Size:      b.pageSize,
	}
	query := p.q.BuildRawQuery(rawReq, b.plan.from, b.plan.to, b.searchAfter, b.spec.Fields, b.plan.clusterName, b.plan.clusterTag, b.plan.jobFilters)
	query["sort"] = []map[string]any{
		{"@timestamp": map[string]any{"order": "desc", "format": "strict_date_optional_time_nanos"}},
		{"_shard_doc": "asc"},
	}
	query["pit"] = map[string]any{"id": p.pitID, "keep_alive": intervalToES(p.q.cfg.StreamPITKeepAlive)}
	query["track_total_hits"] = false
	if p.mode == "single-pit" && len(b.plan.indices) > 0 {
		boolQuery := query["query"].(map[string]any)["bool"].(map[string]any)
		filters := boolQuery["filter"].([]map[string]any)
		boolQuery["filter"] = append(filters, map[string]any{"terms": map[string]any{"_index": b.plan.indices}})
	}
	qctx, cancel := p.q.queryCtx(ctx)
	defer cancel()
	result, err := p.client.SearchPIT(qctx, query, p.q.cfg.StreamPageMaxBytes)
	if err != nil {
		return nil, err
	}
	p.pages++
	if len(result.Hits) == 0 {
		return nil, nil
	}
	b.searchAfter = result.Hits[len(result.Hits)-1].Sort
	return FlattenHits(result.Hits, b.plan.clusterName, true, p.q.cfg.Registry, p.q.cfg.MaxFlattenFields), nil
}

func (p *SharedPITPager) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	if p.pitID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.client.ClosePIT(ctx, p.pitID); err != nil {
		return
	}
}

func joinFields(fields []string) string {
	out := ""
	for i, f := range fields {
		if i > 0 {
			out += ","
		}
		out += f
	}
	return out
}

func dedupeStrings(xs []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
