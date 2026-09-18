package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

type POCChart struct {
	ChartID   string   `json:"chart_id"`
	BranchID  string   `json:"branch_id"`
	Collector string   `json:"collector"`
	Fields    []string `json:"fields"`
	From      string   `json:"from"`
	To        string   `json:"to"`
	PageSize  int      `json:"page_size,omitempty"`
}

type POCCase struct {
	Name   string     `json:"name"`
	Charts []POCChart `json:"charts"`
}

type POCReport struct {
	Case          string `json:"case"`
	Branches      int    `json:"branches"`
	Records       int    `json:"records"`
	PITOpens      int    `json:"pit_opens"`
	SearchCalls   int    `json:"search_calls"`
	ElapsedMs     int64  `json:"elapsed_ms"`
	MarshalBytes  int64  `json:"marshal_bytes"`
	ProtocolParse int    `json:"protocol_parse"`
}

// RunPOCCase 执行单个用例：共享 PIT 拉取全部分支，输出记录 NDJSON 并汇总报告。
func RunPOCCase(ctx context.Context, qsvc *QueryService, cluster, job string, c POCCase, dump io.Writer) (POCReport, error) {
	specs := make([]BranchSpec, 0, len(c.Charts))
	for _, ch := range c.Charts {
		specs = append(specs, BranchSpec{
			BranchID:  ch.BranchID,
			Collector: ch.Collector,
			Job:       job,
			Fields:    ch.Fields,
			From:      ch.From,
			To:        ch.To,
			PageSize:  ch.PageSize,
			Flatten:   true, // POC 对拍基线为 legacy /data/raw 的 flat 形态
		})
	}

	started := time.Now()
	pager, err := qsvc.OpenSharedPIT(ctx, cluster, specs)
	if err != nil {
		return POCReport{}, err
	}
	records := 0
	enc := json.NewEncoder(dump)
	for {
		_, recs, err := pager.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			pager.Close()
			return POCReport{}, err
		}
		for i := range recs {
			if err := enc.Encode(recs[i]); err != nil {
				pager.Close()
				return POCReport{}, err
			}
			records++
		}
	}
	pager.Close()
	elapsed := time.Since(started)
	pitOpens, pages := pager.Stats()

	return POCReport{
		Case:          c.Name,
		Branches:      len(specs),
		Records:       records,
		PITOpens:      pitOpens,
		SearchCalls:   pages,
		ElapsedMs:     elapsed.Milliseconds(),
		MarshalBytes:  0,
		ProtocolParse: 0,
	}, nil
}
