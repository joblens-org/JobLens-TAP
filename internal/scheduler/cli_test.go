// cli_test.go CLI Provider 测试：注入 execCommand 替身验证命令构造与 JSON 解析。
// 需求来源：task-5-brief.md Step 5.5；命令参数对齐 legacy htc_jobs.py / slurm_jobs.py。
package scheduler

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// stubExec 替换全局 execCommand，记录调用并返回预设输出。
func stubExec(t *testing.T, stdout string, wantCmd func(name string, args []string, env []string)) {
	t.Helper()
	orig := execCommand
	t.Cleanup(func() { execCommand = orig })
	execCommand = func(_ context.Context, env []string, name string, args ...string) ([]byte, error) {
		if wantCmd != nil {
			wantCmd(name, args, env)
		}
		return []byte(stdout), nil
	}
}

// TestCondorCLIGetUserJobs condor_q -json（对齐 htc_jobs.py:185-190 的
// condor_q <user> -name <schedd> -pool <pool>，-af 投影改为 -json）。
func TestCondorCLIGetUserJobs(t *testing.T) {
	stubExec(t, `[
		{"ClusterId": 73992885, "ProcId": 0, "Owner": "wzycc", "JobStatus": 2, "QDate": 1789600000},
		{"ClusterId": 1, "ProcId": 1, "Owner": "alice", "JobStatus": 1, "QDate": 1789600000}
	]`, func(name string, args []string, _ []string) {
		if name != "condor_q" {
			t.Errorf("命令名=%q want condor_q", name)
		}
		joined := " " + strings.Join(args, " ") + " "
		for _, want := range []string{" -json ", " wzycc ", " -name ", " schedd1 ", " -pool ", " pool1 "} {
			if !strings.Contains(joined, want) {
				t.Errorf("参数 %q 缺失: %v", want, args)
			}
		}
	})

	p := NewCondorCLIProvider()
	p.schedd, p.pool = "schedd1", "pool1"
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].JobID != "73992885.0" || jobs[0].Status != "running" {
		t.Fatalf("jobs=%+v", jobs)
	}
}

// TestCondorCLIJobExists 对齐 htc_jobs.py:362-367：
// condor_q <user> -constraint 'ClusterId==c && ProcId==p'（整数校验防注入）。
func TestCondorCLIJobExists(t *testing.T) {
	stubExec(t, `[{"ClusterId": 73992885, "ProcId": 0, "Owner": "wzycc", "JobStatus": 2, "QDate": 1789600000}]`,
		func(name string, args []string, _ []string) {
			if name != "condor_q" {
				t.Errorf("命令名=%q", name)
			}
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, "ClusterId==73992885 && ProcId==0") {
				t.Errorf("constraint 缺失: %v", args)
			}
			if !strings.Contains(joined, " wzycc ") && !strings.HasPrefix(joined, "wzycc ") {
				t.Errorf("用户名位置参数缺失: %v", args)
			}
		})

	p := NewCondorCLIProvider()
	ok, err := p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "73992885.0"})
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("作业应存在")
	}

	// 非法 jobid：不应执行命令即报错
	stubExec(t, `[]`, func(_ string, _ []string, _ []string) { t.Error("非法 jobid 不应执行命令") })
	if _, err := p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "1.x"}); err == nil {
		t.Error("非法 jobid 应报错")
	}
}

// TestSlurmCLIGetUserJobs squeue --json -u <user>（对齐 slurm_jobs.py:113-117 的
// squeue -u <user>，--format 改为 --json）。
func TestSlurmCLIGetUserJobs(t *testing.T) {
	stubExec(t, `{"jobs": [
		{"job_id": 12345, "user_name": "wzycc", "job_state": ["RUNNING"],
		 "submit_time": 1789600000, "nodes": "node01", "account": "lhaaso"},
		{"job_id": 12346, "user_name": "alice", "job_state": ["PENDING"], "submit_time": 1789600000}
	]}`, func(name string, args []string, _ []string) {
		if name != "squeue" {
			t.Errorf("命令名=%q want squeue", name)
		}
		joined := " " + strings.Join(args, " ") + " "
		for _, want := range []string{" --json ", " -u ", " wzycc ", " --cluster=cl1 "} {
			if !strings.Contains(joined, want) {
				t.Errorf("参数 %q 缺失: %v", want, args)
			}
		}
	})

	p := NewSlurmCLIProvider()
	p.cluster = "cl1"
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].JobID != "12345" || jobs[0].Status != "running" {
		t.Fatalf("jobs=%+v", jobs)
	}
	if jobs[0].Host != "node01" {
		t.Errorf("Host=%q", jobs[0].Host)
	}
}

// TestSlurmCLIJobExists 对齐 slurm_jobs.py:156-159：squeue -j <jobid> --json。
func TestSlurmCLIJobExists(t *testing.T) {
	stubExec(t, `{"jobs": [{"job_id": 12345, "user_name": "wzycc", "job_state": ["RUNNING"], "submit_time": 1789600000}]}`,
		func(name string, args []string, _ []string) {
			if name != "squeue" {
				t.Errorf("命令名=%q", name)
			}
			joined := " " + strings.Join(args, " ") + " "
			for _, want := range []string{" --json ", " -j ", " 12345 "} {
				if !strings.Contains(joined, want) {
					t.Errorf("参数 %q 缺失: %v", want, args)
				}
			}
		})

	p := NewSlurmCLIProvider()
	ok, err := p.JobExists(context.Background(), Query{Username: "wzycc", JobID: "12345"})
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("作业应存在")
	}
}

// TestCLIExecError 命令失败 → 错误传播（对齐 sub_command 非零退出码报错）。
func TestCLIExecError(t *testing.T) {
	orig := execCommand
	t.Cleanup(func() { execCommand = orig })
	execCommand = func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
		return nil, errors.New("exit status 1")
	}

	if _, err := NewCondorCLIProvider().GetUserJobs(context.Background(), Query{Username: "u"}); err == nil {
		t.Error("condor 命令失败应报错")
	}
	if _, err := NewSlurmCLIProvider().GetUserJobs(context.Background(), Query{Username: "u"}); err == nil {
		t.Error("slurm 命令失败应报错")
	}
}
