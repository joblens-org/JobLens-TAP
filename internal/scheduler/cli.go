// cli.go CLI Provider（os/exec 实现）：condor_q -json / squeue --json。
// 移植权威：legacy/backend/schedulers/htc_jobs.py、slurm_jobs.py
// （-af/--format 投影按 brief 契约改为 JSON 输出，字段语义一致）。
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// execCommand 命令执行器，测试可注入替换（brief Step 5.5）。
// env 为追加的环境变量（在 os.Environ 之上，对齐 Python os.environ.copy() 后覆盖）。
// 超时 10s，对齐 htc_jobs.sub_command / slurm_jobs._run_command 的 timeout=10。
var execCommand = func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, restdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("%s 失败: %s", name, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, fmt.Errorf("执行 %s 失败: %w", name, err)
	}
	return out, nil
}

// CondorCLIProvider 通过 condor_q 命令查询作业（对齐 htc_jobs.py）。
type CondorCLIProvider struct {
	schedd string // 可选：-name 参数（Python 从集群配置注入）
	pool   string // 可选：-pool 参数
}

// NewCondorCLIProvider 构造默认 Condor CLI Provider。
func NewCondorCLIProvider() *CondorCLIProvider { return &CondorCLIProvider{} }

// Name 实现 Provider。
func (p *CondorCLIProvider) Name() string { return "condor-cli" }

// condorArgs 拼接公共 -name/-pool 参数（对齐 htc_jobs.py:185-190）。
func (p *CondorCLIProvider) condorArgs() []string {
	args := make([]string, 0, 4)
	if p.schedd != "" {
		args = append(args, "-name", p.schedd)
	}
	if p.pool != "" {
		args = append(args, "-pool", p.pool)
	}
	return args
}

// GetUserJobs 查询用户作业（对齐 htc_jobs.py:178-257：condor_q <user> ... -json）。
func (p *CondorCLIProvider) GetUserJobs(ctx context.Context, q Query) ([]Job, error) {
	args := append([]string{"-json", q.Username}, p.condorArgs()...)
	out, err := execCommand(ctx, nil, "condor_q", args...)
	if err != nil {
		return nil, err
	}
	var raws []map[string]any
	if err := json.Unmarshal(out, &raws); err != nil {
		return nil, fmt.Errorf("condor_q -json 输出解析失败: %w", err)
	}
	return filterJobs(mapCondorJobs(raws), q, "HepJob_RealGroup"), nil
}

// JobExists 检查作业是否存在（对齐 htc_jobs.py:345-424）：
// jobid 整数校验（防 shell/constraint 注入）+ 用户名位置参数 + constraint 精确匹配。
func (p *CondorCLIProvider) JobExists(ctx context.Context, q Query) (bool, error) {
	clusterID, procID, err := parseCondorJobID(q.JobID)
	if err != nil {
		return false, err
	}
	constraint := fmt.Sprintf("ClusterId==%d && ProcId==%d", clusterID, procID)
	args := append([]string{"-json", q.Username, "-constraint", constraint}, p.condorArgs()...)
	out, err := execCommand(ctx, nil, "condor_q", args...)
	if err != nil {
		return false, err
	}
	var raws []map[string]any
	if err := json.Unmarshal(out, &raws); err != nil {
		return false, fmt.Errorf("condor_q -json 输出解析失败: %w", err)
	}
	wantJobID := fmt.Sprintf("%d.%d", clusterID, procID)
	for _, j := range mapCondorJobs(raws) {
		if j.Owner == q.Username && j.JobID == wantJobID {
			return true, nil
		}
	}
	return false, nil
}

// SlurmCLIProvider 通过 squeue 命令查询作业（对齐 slurm_jobs.py）。
type SlurmCLIProvider struct {
	cluster   string // 可选：--cluster 参数（Python _build_squeue_command）
	slurmConf string // 可选：SLURM_CONF 环境变量（Python slurm_conf_path）
}

// NewSlurmCLIProvider 构造默认 Slurm CLI Provider。
func NewSlurmCLIProvider() *SlurmCLIProvider { return &SlurmCLIProvider{} }

// Name 实现 Provider。
func (p *SlurmCLIProvider) Name() string { return "slurm-cli" }

// squeueArgs 拼接公共 --cluster 参数；env 返回 SLURM_CONF 追加项。
func (p *SlurmCLIProvider) squeueArgs() []string {
	if p.cluster != "" {
		return []string{"--cluster=" + p.cluster}
	}
	return nil
}

func (p *SlurmCLIProvider) squeueEnv() []string {
	if p.slurmConf != "" {
		return []string{"SLURM_CONF=" + p.slurmConf}
	}
	return nil
}

// GetUserJobs 查询用户作业（对齐 slurm_jobs.py:105-144：squeue -u <user> --json）。
func (p *SlurmCLIProvider) GetUserJobs(ctx context.Context, q Query) ([]Job, error) {
	args := append([]string{"--json", "-u", q.Username}, p.squeueArgs()...)
	out, err := execCommand(ctx, p.squeueEnv(), "squeue", args...)
	if err != nil {
		return nil, err
	}
	var body struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(out, &body); err != nil {
		return nil, fmt.Errorf("squeue --json 输出解析失败: %w", err)
	}
	return filterJobs(mapSlurmJobs(body.Jobs), q, "account"), nil
}

// JobExists 检查作业是否存在（对齐 slurm_jobs.py:147-187：squeue -j <jobid> --json）。
func (p *SlurmCLIProvider) JobExists(ctx context.Context, q Query) (bool, error) {
	args := append([]string{"--json", "-j", q.JobID}, p.squeueArgs()...)
	out, err := execCommand(ctx, p.squeueEnv(), "squeue", args...)
	if err != nil {
		return false, err
	}
	var body struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(out, &body); err != nil {
		return false, fmt.Errorf("squeue --json 输出解析失败: %w", err)
	}
	return len(body.Jobs) > 0, nil
}
