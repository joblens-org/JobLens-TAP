package scheduler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLookupJobRejectsInvalidEvidence(t *testing.T) {
	for _, kind := range []string{"slurm-cli", "slurm-restd", "condor-cli", "condor-restd"} {
		cases := map[string]string{
			"null": "null", "missing": `{}`, "null-row": `[null]`, "invalid-row": `[{}]`,
		}
		if strings.HasPrefix(kind, "slurm") {
			cases = map[string]string{
				"missing": `{}`, "null": `null`, "null-jobs": `{"jobs":null}`,
				"object-jobs": `{"jobs":{}}`, "null-row": `{"jobs":[null]}`,
				"invalid-row":         `{"jobs":[{}]}`,
				"errors":              `{"jobs":[],"errors":[{"error_code":1,"error":"denied"}]}`,
				"errors-without-jobs": `{"errors":[{"error_code":1}]}`,
				"invalid-errors":      `{"jobs":[],"errors":{}}`,
				"wrong-id":            `{"jobs":[{"job_id":43,"user_name":"alice"}]}`,
				"trailing":            `{"jobs":[]} {"errors":[1]}`,
			}
		} else if kind == "condor-restd" {
			cases["trailing"] = `[] {"error":"denied"}`
			cases["null-classad"] = `[{"classad":null}]`
			cases["missing-proc"] = `[{"classad":{"clusterid":42,"owner":"alice"}}]`
			cases["invalid-proc"] = `[{"classad":{"clusterid":42,"procid":"oops","owner":"alice"}}]`
			cases["wrong-id"] = `[{"classad":{"clusterid":43,"procid":0,"owner":"alice"}}]`
		} else {
			cases["missing-proc"] = `[{"ClusterId":42,"Owner":"alice"}]`
			cases["invalid-proc"] = `[{"ClusterId":42,"ProcId":0.5,"Owner":"alice"}]`
			cases["wrong-id"] = `[{"ClusterId":43,"ProcId":0,"Owner":"alice"}]`
		}
		for name, body := range cases {
			t.Run(kind+"/"+name, func(t *testing.T) {
				// 前置：调度器在成功传输中返回无效证据。
				provider := evidenceProvider(t, kind, body)
				id := "42"
				if strings.HasPrefix(kind, "condor") {
					id = "42.0"
				}
				// 执行：尝试权威查询。
				job, err := provider.LookupJob(context.Background(), Query{Username: "alice", JobID: id})
				// 断言：失败不能伪装成允许历史回退的不存在。
				if err == nil || job != nil {
					t.Fatalf("无效证据被接受: job=%+v err=%v", job, err)
				}
			})
		}
	}
}

func TestLookupJobAcceptsVerifiedEmptyEvidence(t *testing.T) {
	for _, kind := range []string{"slurm-cli", "slurm-restd", "condor-cli", "condor-restd"} {
		t.Run(kind, func(t *testing.T) {
			// 前置：有效空集合，无上游错误。
			body, id := `[]`, "42.0"
			if strings.HasPrefix(kind, "slurm") {
				body, id = `{"jobs":[],"errors":[]}`, "42"
			}
			provider := evidenceProvider(t, kind, body)
			// 执行：权威查询。
			job, err := provider.LookupJob(context.Background(), Query{JobID: id})
			// 断言：有效空集合才表示不存在。
			if job != nil || err != nil {
				t.Fatalf("job=%+v err=%v", job, err)
			}
		})
	}
}

func evidenceProvider(t *testing.T, kind, body string) JobLookup {
	t.Helper()
	if strings.HasSuffix(kind, "cli") {
		original := execCommand
		t.Cleanup(func() { execCommand = original })
		execCommand = func(context.Context, []string, string, ...string) ([]byte, error) { return []byte(body), nil }
		if kind == "condor-cli" {
			return NewCondorCLIProvider()
		}
		return NewSlurmCLIProvider()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprint(w, body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	if kind == "condor-restd" {
		return NewCondorRestdProvider(server.URL, "schedd", server.Client())
	}
	return NewSlurmRestdProvider(server.URL, "", server.Client())
}
