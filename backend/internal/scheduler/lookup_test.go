package scheduler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func lookupFixture(t *testing.T, kind, rows string) Provider {
	t.Helper()
	condor := strings.HasPrefix(kind, "condor")
	body := `{"jobs":[` + rows + `]}`
	if condor {
		body = `[` + rows + `]`
	}
	if strings.HasSuffix(kind, "cli") {
		original := execCommand
		t.Cleanup(func() { execCommand = original })
		execCommand = func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
			if slices.Contains(args, "alice") || slices.Contains(args, "-u") {
				t.Errorf("查询不应按用户名过滤: %v", args)
			}
			if condor {
				if name != "condor_q" || !slices.Contains(args, "ClusterId==42 && ProcId==0") {
					t.Errorf("Condor 查询参数错误: %s %v", name, args)
				}
			} else if name != "squeue" || !slices.Contains(args, "-j") || !slices.Contains(args, "42") {
				t.Errorf("Slurm 查询参数错误: %s %v", name, args)
			}
			return []byte(body), nil
		}
		if condor {
			return NewCondorCLIProvider()
		}
		return NewSlurmCLIProvider()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if condor {
			if r.URL.Query().Get("constraint") != "ClusterId==42 && ProcId==0" {
				t.Errorf("查询约束错误: %s", r.URL.RawQuery)
			}
			for _, field := range []string{"Owner", "ClusterId", "ProcId", "Qdate"} {
				if !slices.Contains(strings.Split(r.URL.Query().Get("projection"), ","), field) {
					t.Errorf("投影缺少 %s", field)
				}
			}
		} else if r.URL.Path != "/slurm/v0.0.44/job/42" || r.URL.RawQuery != "" {
			t.Errorf("查询路径错误: %s", r.URL)
		}
		if _, err := fmt.Fprint(w, body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	if condor {
		return NewCondorRestdProvider(server.URL, "schedd", server.Client())
	}
	return NewSlurmRestdProvider(server.URL, "", server.Client())
}

func TestLookupJob_whenResponseVaries(t *testing.T) {
	for _, kind := range []string{"condor-cli", "condor-restd", "slurm-cli", "slurm-restd"} {
		for _, scenario := range []string{"foreign", "own", "absent", "wrong-id", "ambiguous"} {
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				// 前置：同一编号可属于其他用户，上游也可能返回无关或重复记录。
				owner, id, queryID := "bob", 42, "42"
				if scenario == "own" {
					owner = "alice"
				}
				if scenario == "wrong-id" {
					id = 43
				}
				row := fmt.Sprintf(`{"job_id":%d,"user_name":%q,"submit_time":1704067200}`, id, owner)
				if strings.HasPrefix(kind, "condor") {
					queryID = "42.0"
					row = fmt.Sprintf(`{"owner":%q,"clusterid":%d,"procid":0,"qdate":1704067200}`, owner, id)
					if kind == "condor-restd" {
						row = `{"classad":` + row + `}`
					}
				}
				if scenario == "absent" {
					row = ""
				}
				if scenario == "ambiguous" {
					row += "," + row
				}
				provider := lookupFixture(t, kind, row)
				lookup, ok := provider.(interface {
					LookupJob(context.Context, Query) (*Job, error)
				})
				if !ok {
					t.Fatal("provider 缺少 LookupJob")
				}
				// 执行：查找实际作业身份，不以请求者过滤。
				job, err := lookup.LookupJob(context.Background(), Query{Username: "alice", JobID: queryID})
				// 断言：仅唯一、精确编号匹配可返回权威身份。
				if scenario == "ambiguous" || scenario == "wrong-id" {
					if err == nil || job != nil {
						t.Fatalf("歧义应报错: job=%+v err=%v", job, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "absent" {
					if job != nil {
						t.Fatalf("应不存在: %+v", job)
					}
					return
				}
				if job == nil || job.Owner != owner || job.JobID != queryID || job.QueueTime != "2024-01-01 08:00:00" {
					t.Fatalf("身份或提交时间错误: %+v", job)
				}
			})
		}
	}
}

func TestJobExists_whenForeignOrWrongID(t *testing.T) {
	for _, kind := range []string{"slurm-cli", "slurm-restd"} {
		for _, row := range []string{`{"job_id":42,"user_name":"bob"}`, `{"job_id":43,"user_name":"alice"}`} {
			t.Run(kind+row, func(t *testing.T) {
				// 前置：上游返回外部用户或不同编号的作业。
				provider := lookupFixture(t, kind, row)
				// 执行：请求 alice 的 42。
				exists, err := provider.JobExists(context.Background(), Query{Username: "alice", JobID: "42"})
				// 断言：不能授权。
				if err != nil || exists {
					t.Fatalf("exists=%v err=%v", exists, err)
				}
			})
		}
	}
}

func TestSlurmLookupJob_whenHTTPFailure(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			// 前置：单作业接口返回指定 HTTP 状态。
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
			defer server.Close()
			var provider Provider = NewSlurmRestdProvider(server.URL, "", server.Client())
			lookup, ok := provider.(interface {
				LookupJob(context.Context, Query) (*Job, error)
			})
			if !ok {
				t.Fatal("provider 缺少 LookupJob")
			}
			// 执行：读取权威身份。
			job, err := lookup.LookupJob(context.Background(), Query{JobID: "42"})
			// 断言：仅 404 表示不存在。
			if job != nil || (err != nil) != (status != http.StatusNotFound) {
				t.Fatalf("job=%+v err=%v", job, err)
			}
		})
	}
}
