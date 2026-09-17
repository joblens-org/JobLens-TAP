package service

import (
	"context"

	"github.com/joblens/tap/internal/model"
)

// RecordSink 进程内记录消费者：branchID 为该批记录所属分支（POC 以 collector 标识）。
type RecordSink func(branchID string, records []model.Record) error

// StreamRawInProc 与 StreamRaw 同语义，但不经过 HTTP/消息 marshal 层，
// 直接把结构化记录交给 sink。POC 阶段以单 collector 请求为输入。
func (s *StreamService) StreamRawInProc(
	ctx context.Context,
	req *model.RawStreamRequest,
	clusterIDs []string,
	sink RecordSink,
) (*model.StreamDone, error) {
	branch := req.Collector
	emit := func(msg model.StreamMessage) error {
		if msg.Type != model.StreamTypeRecords {
			return nil
		}
		sr, ok := msg.Data.(model.StreamRecords)
		if !ok {
			return nil
		}
		recs, ok := sr.Records.([]model.Record)
		if !ok || len(recs) == 0 {
			return nil
		}
		return sink(branch, recs)
	}
	return s.StreamRaw(ctx, req, clusterIDs, emit)
}
