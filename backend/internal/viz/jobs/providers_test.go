package jobs

// providers_test.go 验证多 schedd / 多 tag 并行编排：聚合、partial 标记、
// jobSubmitTime 倒序、跨 tag 的 OR 存在性判定与 pool 校验。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/model"
)

// condorTestServer 返回一个伪 htcondor-restd：/v1/jobs/{schedd}。
// failSchedd 命中时返回 500；其余返回两条 classad（qdate 递增可控排序）。
func condorTestServer(t *testing.T, failSchedd string) (*httptest.Server, func(string) int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		schedd := strings.TrimPrefix(r.URL.Path, "/v1/jobs/")
		mu.Lock()
		hits[schedd]++
		mu.Unlock()
		if schedd == failSchedd {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		classads := []map[string]any{
			{"classad": map[string]any{
				"clusterid": 1, "procid": 0, "owner": "alice", "jobstatus": 2,
				"qdate": 1_000, "hepjob_realgroup": "g", "hepjob_jobtype": "t",
			}},
			{"classad": map[string]any{
				"clusterid": 2, "procid": 0, "owner": "alice", "jobstatus": 1,
				"qdate": 2_000, "hepjob_realgroup": "g", "hepjob_jobtype": "t",
			}},
		}
		_ = json.NewEncoder(w).Encode(classads)
	}))
	t.Cleanup(srv.Close)
	return srv, func(schedd string) int {
		mu.Lock()
		defer mu.Unlock()
		return hits[schedd]
	}
}

func condorRC(tags []string) *ResolvedCluster {
	return &ResolvedCluster{
		Meta:  &model.ClusterMeta{Name: "c", Type: "condor", Tags: tags},
		Entry: cluster.MappingEntry{Pool: "p"},
		Name:  "c",
		Type:  "condor",
	}
}

func TestQueryUserJobsAcrossTagsAggregatesAndSorts(t *testing.T) {
	srv, hits := condorTestServer(t, "")
	viz := &config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}
	rc := condorRC([]string{"s1", "s2"})

	jobs, partial, err := queryUserJobsAcrossTags(context.Background(), viz, rc, "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	if partial {
		t.Fatal("无失败不应 partial")
	}
	if len(jobs) != 4 {
		t.Fatalf("聚合应得 4 条，got=%d", len(jobs))
	}
	if hits("s1") != 1 || hits("s2") != 1 {
		t.Fatalf("应各查一次：s1=%d s2=%d", hits("s1"), hits("s2"))
	}
	// jobSubmitTime 倒序：qdate=2000 的 jobId 2.0 在前。
	if jobs[0]["jobId"] != "2.0" {
		t.Fatalf("首条应为最新：%v", jobs[0]["jobId"])
	}
}

func TestQueryUserJobsAcrossTagsPartialOnFailure(t *testing.T) {
	srv, hits := condorTestServer(t, "bad")
	viz := &config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}
	rc := condorRC([]string{"s1", "bad"})

	jobs, partial, err := queryUserJobsAcrossTags(context.Background(), viz, rc, "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !partial {
		t.Fatal("单 schedd 失败应 partial=true")
	}
	if len(jobs) != 2 {
		t.Fatalf("仅成功 schedd 的作业：got=%d", len(jobs))
	}
	if hits("s1") != 1 || hits("bad") != 1 {
		t.Fatalf("两个 schedd 都应被查询：s1=%d bad=%d", hits("s1"), hits("bad"))
	}
}

func TestQueryUserJobsRequiresPoolForCondorRestd(t *testing.T) {
	viz := &config.VizConfig{CondorBackend: "restd"}
	rc := &ResolvedCluster{
		Meta: &model.ClusterMeta{Name: "c", Type: "condor", Tags: []string{"s1"}},
		Type: "condor",
	}
	if _, _, err := queryUserJobsAcrossTags(context.Background(), viz, rc, "alice", nil); err == nil {
		t.Fatal("condor restd 缺 pool 应报错")
	}
}

func TestJobExistsAcrossTagsOrSemantics(t *testing.T) {
	srv, _ := condorTestServer(t, "bad")
	viz := &config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}
	rc := condorRC([]string{"s1", "bad"})

	exists, err := jobExistsAcrossTags(context.Background(), viz, rc, "alice", "1.0", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("任一 tag 命中即存在")
	}
}

func TestJobExistsAcrossTagsAllFailReturnsUnavailable(t *testing.T) {
	srv, _ := condorTestServer(t, "s1")
	viz := &config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}
	rc := condorRC([]string{"s1"})

	exists, err := jobExistsAcrossTags(context.Background(), viz, rc, "alice", "1.0", nil)
	if exists {
		t.Fatal("全部失败不能报告为存在")
	}
	if !errors.Is(err, ErrSchedulerUnavailable) {
		t.Fatalf("全部失败应返回上游异常，got=%v", err)
	}
}

func TestFindJobsAcrossTagsAllFailReturnsUnavailable(t *testing.T) {
	srv, _ := condorTestServer(t, "s1")
	viz := &config.VizConfig{CondorBackend: "restd", CondorRestdBaseURL: srv.URL}
	rc := condorRC([]string{"s1"})

	jobs, err := findJobsAcrossTags(context.Background(), viz, rc, "alice", "1.0", nil)
	if len(jobs) != 0 {
		t.Fatalf("全部失败不应返回作业：%v", jobs)
	}
	if !errors.Is(err, ErrSchedulerUnavailable) {
		t.Fatalf("全部失败应返回上游异常，got=%v", err)
	}
}

func TestResolveTagsUsesGroupScheddMap(t *testing.T) {
	rc := &ResolvedCluster{
		Meta: &model.ClusterMeta{Name: "c", Type: "condor", Tags: []string{"fallback"}},
		Entry: cluster.MappingEntry{
			GroupScheddMap: map[string]string{"juno": "schedd-juno"},
			FallbackSchedd: "schedd-default",
		},
		Type: "condor",
	}
	tags := cluster.ResolveTags(rc.Meta, rc.Entry, []string{"juno"})
	if len(tags) != 1 || tags[0] != "schedd-juno" {
		t.Fatalf("tags=%v", tags)
	}
	tags = cluster.ResolveTags(rc.Meta, rc.Entry, []string{"unknown"})
	if len(tags) != 1 || tags[0] != "schedd-default" {
		t.Fatalf("fallback tags=%v", tags)
	}
}
