package service

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/joblens/tap/internal/model"
)

// RecordSink 进程内记录消费者：branchID 为该批记录所属分支（采集器分支）。
type RecordSink func(branchID string, records []model.Record) error

// StreamRawInProc 多分支进程内流（正式版）：
// 同 cluster 的多个采集器分支共享一个 PIT、并发预取分页，记录直接经 sink 交付，
// 不经过 HTTP/StreamMessage 编解码与 TAP 流式预算。
// 任一分支错误即终止（兄弟分支随 pager 关闭释放）；sink 返回错误同样终止并释放。
func (s *StreamService) StreamRawInProc(
	ctx context.Context,
	clusterRef string,
	specs []BranchSpec,
	sink RecordSink,
) (*model.StreamDone, error) {
	if len(specs) == 0 {
		return nil, NewQueryError(400, ErrKindInvalidRequest, "no branches")
	}
	pager, err := s.q.OpenSharedPIT(ctx, clusterRef, specs)
	if err != nil {
		return nil, err
	}
	defer pager.Close()

	started := time.Now()
	returned := 0
	for {
		branchID, recs, err := pager.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(recs) == 0 {
			continue
		}
		returned += len(recs)
		if sink != nil {
			if err := sink(branchID, recs); err != nil {
				return nil, err
			}
		}
	}
	return &model.StreamDone{
		Status:     "success",
		Complete:   true,
		StopReason: "exhausted",
		Returned:   returned,
		DurationMs: time.Since(started).Milliseconds(),
	}, nil
}
