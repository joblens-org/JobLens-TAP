package detail

import (
	"context"
	"errors"
	"io"
	"iter"

	"github.com/joblens/tap/internal/model"
	"github.com/joblens/tap/internal/service"
)

// BranchPlan 单个上游分支描述符（对齐 Python services/detail_collectors.py BranchPlan）。
// 分支 key = (Collector, FromTime, ToTime)：同采集器同窗口的图合并为一个分支，
// 字段取并集只查询一次，记录按 ChartIDs 扇出到各图。
type BranchPlan struct {
	BranchID  string
	Collector string
	Fields    []string
	FromTime  string
	ToTime    string
	FullRange bool
	ChartIDs  []string
	Source    string // "raw"（默认）| "timeseries"
	// AggregatedOutputs/IntervalMS 仅 timeseries 分支使用（Task 11）。
	AggregatedOutputs []string
	IntervalMS        int
}

// StreamDone 多分支汇总后的终态（对齐 collector_messages 聚合 Done 语义）。
type StreamDone struct {
	Returned       int
	Complete       bool
	Truncated      bool
	StopReason     string
	FailedClusters []string
}

// BranchEvent 上游事件：记录批（Plan 非 nil）或终态聚合 Done（Plan 为 nil，仅一个）。
type BranchEvent struct {
	Plan    *BranchPlan
	Records []model.Record
	Done    *StreamDone
}

// BranchPager 共享 PIT 分页器窄接口（service.SharedPITPager 满足）。
type BranchPager interface {
	Next(ctx context.Context) (branchID string, records []model.Record, err error)
	Close()
}

// PagerOpener 打开共享 PIT 分页器（生产由 service.QueryService 适配）。
type PagerOpener interface {
	OpenPager(ctx context.Context, clusterRef string, specs []service.BranchSpec, opts service.SharedPITOptions) (BranchPager, error)
}

// RecordStream 进程内上游记录流（替代 viz→TAP HTTP）。
//
// 契约（对齐 Python collector_messages）：
//   - 同一分支内记录顺序保持，事件按就绪顺序交错；
//   - 终态恰好一个聚合 Done：returned 求和、complete 取与、failed_clusters 并集；
//   - 上游错误是终态，释放全部兄弟分支（不再有部分数据形态）；
//   - 调用方提前退出（break/return）随迭代器释放分页器（取消并关闭 PIT）。
type RecordStream interface {
	Messages(ctx context.Context, branches []BranchPlan) iter.Seq2[BranchEvent, error]
}

// UpstreamConfig 上游装配参数。
type UpstreamConfig struct {
	ClusterRef  string
	Job         string
	Concurrency int
	// Budget 单层拉取预算（跨分支共享）；零值不限。
	Budget service.StreamBudget
	// Admission/Identity 并发准入（可选；Identity.Cluster 为空时按 ClusterRef 计数）。
	Admission *Admission
	Identity  QueryIdentity
}

// ServiceRecordStream 基于 service 共享 PIT 的 RecordStream 实现。
type ServiceRecordStream struct {
	opener     PagerOpener
	aggregator AggregatedFetcher
	cfg        UpstreamConfig
}

func NewServiceRecordStream(q *service.QueryService, cfg UpstreamConfig) *ServiceRecordStream {
	return &ServiceRecordStream{
		opener:     NewQueryServiceOpener(q),
		aggregator: &ServiceAggregatedFetcher{Query: q},
		cfg:        cfg,
	}
}

func NewRecordStreamWithOpener(opener PagerOpener, cfg UpstreamConfig) *ServiceRecordStream {
	return &ServiceRecordStream{opener: opener, cfg: cfg}
}

// NewRecordStreamWithDeps 注入 opener 与聚合取数（测试或不启用聚合时 aggregator 可为 nil）。
func NewRecordStreamWithDeps(opener PagerOpener, aggregator AggregatedFetcher, cfg UpstreamConfig) *ServiceRecordStream {
	return &ServiceRecordStream{opener: opener, aggregator: aggregator, cfg: cfg}
}

type queryServiceOpener struct{ q *service.QueryService }

// NewQueryServiceOpener 用 *service.QueryService 适配 PagerOpener。
func NewQueryServiceOpener(q *service.QueryService) PagerOpener {
	return queryServiceOpener{q: q}
}

func (o queryServiceOpener) OpenPager(ctx context.Context, clusterRef string, specs []service.BranchSpec, opts service.SharedPITOptions) (BranchPager, error) {
	return o.q.OpenSharedPITWithOptions(ctx, clusterRef, specs, opts)
}

func (s *ServiceRecordStream) Messages(ctx context.Context, branches []BranchPlan) iter.Seq2[BranchEvent, error] {
	return func(yield func(BranchEvent, error) bool) {
		identity := s.cfg.Identity
		if identity.Cluster == "" {
			identity.Cluster = s.cfg.ClusterRef
		}
		if err := s.cfg.Admission.Enter(identity); err != nil {
			yield(BranchEvent{}, err)
			return
		}
		defer s.cfg.Admission.Leave(identity)

		specs := make([]service.BranchSpec, 0, len(branches))
		planByID := make(map[string]BranchPlan, len(branches))
		var aggregatedPlans []BranchPlan
		for _, b := range branches {
			if b.Source == "timeseries" {
				if s.aggregator != nil {
					aggregatedPlans = append(aggregatedPlans, b)
				}
				continue
			}
			specs = append(specs, service.BranchSpec{
				BranchID:  b.BranchID,
				Collector: b.Collector,
				Job:       s.cfg.Job,
				Fields:    dataRootFields(b.Fields),
				From:      b.FromTime,
				To:        b.ToTime,
				FullRange: b.FullRange,
			})
			planByID[b.BranchID] = b
		}
		if len(specs) == 0 && len(aggregatedPlans) == 0 {
			yield(BranchEvent{Done: &StreamDone{Complete: true, StopReason: "exhausted"}}, nil)
			return
		}
		returned := 0
		if len(specs) > 0 {
			pager, err := s.opener.OpenPager(ctx, s.cfg.ClusterRef, specs, service.SharedPITOptions{
				Concurrency: s.cfg.Concurrency,
				Budget:      s.cfg.Budget,
			})
			if err != nil {
				yield(BranchEvent{}, err)
				return
			}
			defer pager.Close()

			for {
				branchID, recs, err := pager.Next(ctx)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					yield(BranchEvent{}, err)
					return
				}
				plan, ok := planByID[branchID]
				if !ok || len(recs) == 0 {
					continue
				}
				returned += len(recs)
				if !yield(BranchEvent{Plan: &plan, Records: recs}, nil) {
					return
				}
			}
		}
		// 聚合分支：串行于 raw 分支之后（Python 为并发交错到达；内容完整、顺序差异已记录）。
		for i := range aggregatedPlans {
			plan := aggregatedPlans[i]
			points, err := s.aggregator.FetchAggregated(ctx, plan, s.cfg.ClusterRef, s.cfg.Job)
			if err != nil {
				yield(BranchEvent{}, err)
				return
			}
			if len(points) == 0 {
				continue
			}
			records := make([]model.Record, 0, len(points))
			for _, point := range points {
				records = append(records, rawPointToRecord(point))
			}
			returned += len(records)
			if !yield(BranchEvent{Plan: &plan, Records: records}, nil) {
				return
			}
		}
		yield(BranchEvent{Done: &StreamDone{Returned: returned, Complete: true, StopReason: "exhausted"}}, nil)
	}
}
