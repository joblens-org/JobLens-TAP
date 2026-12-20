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

// defaultBranchConcurrency 多分支并发度默认值（对齐 Python StreamSettings.branch_concurrency）。
const defaultBranchConcurrency = 3

// BranchSpec 上游分支描述（正式版；detail.BranchPlan 由此转换）。
type BranchSpec struct {
	BranchID  string
	Collector string
	Job       string
	Fields    []string
	From, To  string
	PageSize  int  // 0 = 按 registry 推荐值/默认页大小解析
	FullRange bool // true 时 From/To 忽略，由 ES 发现时间范围（relay/share 依赖）
	// Flatten true = 平铺 data.* 到 Fields（legacy /data/raw 默认形态）；
	// false = 保留嵌套 Data（detail 管线与 adapt 层依赖，Python detail 流用 flatten=false）。
	Flatten bool
}

// SharedPITOptions 共享 PIT 分页器选项。
type SharedPITOptions struct {
	// Concurrency 分支并发度（同一时刻在途的 ES search 数）；<=0 取 defaultBranchConcurrency。
	Concurrency int
	// Routing PIT routing 键。"" = 方案 A（按 cluster_name 共享单 PIT，空 routing）；
	// 非空时沿用 TAP routing 语义（方案 B 的 per-tag 形态由调用方逐 tag 打开）。
	Routing string
	// Budget 单层拉取预算（记录/字节），跨分支共享；零值不限。
	Budget StreamBudget
}

type sharedPITBranch struct {
	spec        BranchSpec
	plan        *rawQueryPlan
	pageSize    int
	searchAfter []any // 仅所属分支 goroutine 访问
}

// branchPageItem 分支分页交付单元。
type branchPageItem struct {
	branchID string
	records  []model.Record
	err      error
}

// SharedPITPager 同一 cluster 多分支共享一个 PIT 的并发分页器。
//
// 并发模型（对齐 TAP startPITPrefetch 的 channel-1 模式）：
//   - 每分支一个 goroutine：交付一页后立即开始下一页的 ES search（与消费重叠）；
//   - 交付通道 buffered-1，任一分支最多 1 页待消费 + 1 页在途；
//   - 分支并发度由信号量控制（仅约束在途 search 数，不约束等待交付）；
//   - ctx 取消或 Close 时：取消所有分支、等待退出、关闭 PIT（幂等）。
type SharedPITPager struct {
	q      *QueryService
	client *repository.ESClient
	mode   string
	pitID  string

	branches []*sharedPITBranch
	out      chan branchPageItem
	sem      chan struct{}
	budget   *budgetTracker

	pctx      context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closeOnce sync.Once

	mu       sync.Mutex
	pitOpens int
	pages    int
}

// Stats 返回 PIT 建立次数与分页 search 次数（只读快照，可在 Close 后调用）。
func (p *SharedPITPager) Stats() (pitOpens, pages int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pitOpens, p.pages
}

// OpenSharedPIT 打开共享 PIT 分页器（默认选项：并发度 defaultBranchConcurrency、空 routing）。
func (s *QueryService) OpenSharedPIT(ctx context.Context, clusterRef string, specs []BranchSpec) (*SharedPITPager, error) {
	return s.OpenSharedPITWithOptions(ctx, clusterRef, specs, SharedPITOptions{})
}

// OpenSharedPITWithOptions 打开共享 PIT 分页器。
// 同 cluster_name 的所有分支共享一个 PIT（方案 A：routing 传空，查询经 _index 过滤区分分支）。
func (s *QueryService) OpenSharedPITWithOptions(ctx context.Context, clusterRef string, specs []BranchSpec, opts SharedPITOptions) (*SharedPITPager, error) {
	if len(specs) == 0 {
		return nil, fmt.Errorf("no branches")
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = defaultBranchConcurrency
	}
	p := &SharedPITPager{
		q: s, mode: "single-pit",
		out:    make(chan branchPageItem, 1),
		sem:    make(chan struct{}, concurrency),
		budget: newBudgetTracker(opts.Budget),
	}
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
			FullRange: spec.FullRange,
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
	pitID, err := p.client.OpenPIT(qctx, dedupeStrings(allIndices), opts.Routing, s.cfg.StreamPITKeepAlive)
	if err != nil {
		return nil, err
	}
	p.pitID = pitID
	p.pitOpens = 1

	// pager 生命周期独立于 Open 的请求 ctx：由 Close/取消显式结束。
	p.pctx, p.cancel = context.WithCancel(context.Background())
	p.wg.Add(len(p.branches))
	for _, b := range p.branches {
		go p.runBranch(p.pctx, b)
	}
	go func() {
		p.wg.Wait()
		close(p.out)
	}()
	return p, nil
}

// runBranch 单分支分页循环：交付一页后立即预取下一页（channel-1 重叠）。
func (p *SharedPITPager) runBranch(pctx context.Context, b *sharedPITBranch) {
	defer p.wg.Done()
	for {
		recs, last, err := p.fetchPage(pctx, b)
		if err != nil {
			if pctx.Err() != nil {
				return
			}
			_ = p.emit(pctx, branchPageItem{branchID: b.spec.BranchID, err: err})
			return
		}
		if len(recs) == 0 {
			return // 空页 = 分支耗尽，不交付
		}
		if !p.emit(pctx, branchPageItem{branchID: b.spec.BranchID, records: recs}) {
			return // pager 已取消
		}
		if last {
			return
		}
	}
}

// fetchPage 拉取分支下一页（受并发槽约束）。
func (p *SharedPITPager) fetchPage(pctx context.Context, b *sharedPITBranch) ([]model.Record, bool, error) {
	select {
	case p.sem <- struct{}{}:
	case <-pctx.Done():
		return nil, false, pctx.Err()
	}
	defer func() { <-p.sem }()

	if pctx.Err() != nil {
		return nil, false, pctx.Err()
	}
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
	qctx, cancel := p.q.queryCtx(pctx)
	defer cancel()
	result, err := p.client.SearchPIT(qctx, query, p.q.cfg.StreamPageMaxBytes)
	if err != nil {
		return nil, false, err
	}
	p.mu.Lock()
	p.pages++
	p.mu.Unlock()
	if err := p.budget.Add(len(result.Hits), result.RawBytes); err != nil {
		return nil, false, err
	}
	if len(result.Hits) == 0 {
		return nil, true, nil
	}
	b.searchAfter = result.Hits[len(result.Hits)-1].Sort
	recs := FlattenHits(result.Hits, b.plan.clusterName, b.spec.Flatten, p.q.cfg.Registry, p.q.cfg.MaxFlattenFields)
	return recs, len(recs) < b.pageSize, nil
}

// emit 交付一个分页单元；pager 取消时返回 false。
func (p *SharedPITPager) emit(pctx context.Context, item branchPageItem) bool {
	select {
	case p.out <- item:
		return true
	case <-pctx.Done():
		return false
	}
}

// Next 交付下一个就绪的分支页：全部完成返回 io.EOF。
// ctx 取消时自动 Close（取消分支并释放 PIT）；上游错误返回后由调用方 Close（幂等）。
func (p *SharedPITPager) Next(ctx context.Context) (string, []model.Record, error) {
	// 取消后不再交付剩余页：保证取消是终态（避免与 out 就绪项的 select 竞争）。
	if err := ctx.Err(); err != nil {
		p.Close()
		return "", nil, err
	}
	select {
	case item, ok := <-p.out:
		if !ok {
			return "", nil, io.EOF
		}
		if item.err != nil {
			p.Close()
			return "", nil, item.err
		}
		return item.branchID, item.records, nil
	case <-ctx.Done():
		p.Close()
		return "", nil, ctx.Err()
	}
}

// Close 取消全部分支、等待退出并关闭 PIT（幂等，可并发调用）。
func (p *SharedPITPager) Close() {
	p.closeOnce.Do(func() {
		if p.cancel != nil {
			p.cancel()
			p.wg.Wait()
		}
		if p.pitID == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = p.client.ClosePIT(ctx, p.pitID)
	})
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
