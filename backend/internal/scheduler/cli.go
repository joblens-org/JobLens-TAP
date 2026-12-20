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
	"slices"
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
// 零值 = 裸命令（不带 -name/-pool）；生产参数经 With* 注入（legacy 来自 ClusterConfig）。
type CondorCLIProvider struct {
	schedd string
	pool   string
}

// NewCondorCLIProvider 构造默认 Condor CLI Provider。
func NewCondorCLIProvider() *CondorCLIProvider { return &CondorCLIProvider{} }

// WithSchedd 注入 -name 参数（对齐 htc_jobs.py:186）。
func (p *CondorCLIProvider) WithSchedd(schedd string) *CondorCLIProvider {
	p.schedd = schedd
	return p
}

// WithPool 注入 -pool 参数（对齐 htc_jobs.py:189）。
func (p *CondorCLIProvider) WithPool(pool string) *CondorCLIProvider {
	p.pool = pool
	return p
}

// Name 实现 Provider。
func (p *CondorCLIProvider) Name() string { return "condor-cli" }

// condorArgs 拼接可选 -name/-pool 参数。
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

// GetUserJobs 查询用户作业（对齐 htc_jobs.py:178-257：condor_q <user> -json ...）。
// condor_q -json 输出顶层数组、CamelCase 键，小写化后与 restd classad 同构。
func (p *CondorCLIProvider) GetUserJobs(ctx context.Context, q Query) ([]Job, error) {
	args := append([]string{"-json", q.Username}, p.condorArgs()...)
	jobs, err := p.runCondorQ(ctx, args)
	if err != nil {
		return nil, err
	}
	return filterByOwner(jobs, q), nil
}

// JobExists 检查作业是否存在（对齐 htc_jobs.py:345-424）：
// jobid 整数校验（防 shell/constraint 注入，:351-359）+ 用户名位置参数 + constraint。
func (p *CondorCLIProvider) JobExists(ctx context.Context, q Query) (bool, error) {
	clusterID, procID, err := parseCondorJobID(q.JobID)
	if err != nil {
		return false, err
	}
	constraint := fmt.Sprintf("ClusterId==%d && ProcId==%d", clusterID, procID)
	args := append([]string{"-json", q.Username, "-constraint", constraint}, p.condorArgs()...)
	jobs, err := p.runCondorQ(ctx, args)
	if err != nil {
		return false, err
	}
	wantJobID := fmt.Sprintf("%d.%d", clusterID, procID)
	job, err := uniqueJob(jobs, wantJobID)
	return ownedJob(job, err, q.Username)
}

// runCondorQ 执行 condor_q 并解析 JSON 数组输出，映射为 Job（schedd 记入 Raw，
// 对齐 get_user_jobs_multi 的 job["schedd"] 附加，htc_jobs.py:280）。
func (p *CondorCLIProvider) runCondorQ(ctx context.Context, args []string) ([]Job, error) {
	out, err := execCommand(ctx, nil, "condor_q", args...)
	if err != nil {
		return nil, err
	}
	var raws []map[string]any
	if err := json.Unmarshal(out, &raws); err != nil {
		return nil, fmt.Errorf("condor_q -json 输出解析失败: %w", err)
	}
	strict := slices.Contains(args, "-attributes")
	if strict && raws == nil {
		return nil, ErrInvalidJobEvidence
	}
	jobs := make([]Job, 0, len(raws))
	for _, raw := range raws {
		if strict && !validCondorIdentity(normalizeClassadKeys(raw)) {
			return nil, ErrInvalidJobEvidence
		}
		if raw == nil {
			continue
		}
		jobs = append(jobs, mapCondorClassad(normalizeClassadKeys(raw), p.schedd))
	}
	return jobs, nil
}

// SlurmCLIProvider 通过 squeue 命令查询作业（对齐 slurm_jobs.py）。
// 零值 = 裸命令；cluster/slurmConf 经 With* 注入（legacy 来自 ClusterConfig）。
type SlurmCLIProvider struct {
	cluster   string
	slurmConf string
}

// NewSlurmCLIProvider 构造默认 Slurm CLI Provider。
func NewSlurmCLIProvider() *SlurmCLIProvider { return &SlurmCLIProvider{} }

// WithCluster 注入 --cluster 参数（对齐 slurm_jobs.py:98-102 _build_squeue_command）。
func (p *SlurmCLIProvider) WithCluster(cluster string) *SlurmCLIProvider {
	p.cluster = cluster
	return p
}

// WithSlurmConf 注入 SLURM_CONF 环境变量（对齐 slurm_jobs.py:120-122）。
func (p *SlurmCLIProvider) WithSlurmConf(path string) *SlurmCLIProvider {
	p.slurmConf = path
	return p
}

// Name 实现 Provider。
func (p *SlurmCLIProvider) Name() string { return "slurm-cli" }

// squeueArgs 拼接可选 --cluster 参数；squeueEnv 返回 SLURM_CONF 追加项。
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

// runSqueue 执行 squeue --json 并解析 {"jobs": [...]}（与 restd JSON 同构）。
func (p *SlurmCLIProvider) runSqueue(ctx context.Context, args []string) ([]Job, error) {
	args = append([]string{"--json"}, args...)
	args = append(args, p.squeueArgs()...)
	out, err := execCommand(ctx, p.squeueEnv(), "squeue", args...)
	if err != nil {
		return nil, err
	}
	raws, err := decodeSlurmJobs(strings.NewReader(string(out)))
	if err != nil {
		return nil, fmt.Errorf("squeue --json 输出解析失败: %w", err)
	}
	return mapSlurmJobs(raws), nil
}

// GetUserJobs 查询用户作业（对齐 slurm_jobs.py:105-144：squeue -u <user> --json）。
func (p *SlurmCLIProvider) GetUserJobs(ctx context.Context, q Query) ([]Job, error) {
	jobs, err := p.runSqueue(ctx, []string{"-u", q.Username})
	if err != nil {
		return nil, err
	}
	return filterByOwner(jobs, q), nil
}

// JobExists 检查作业是否存在（对齐 slurm_jobs.py:147-187：squeue -j <jobid> --json）。
func (p *SlurmCLIProvider) JobExists(ctx context.Context, q Query) (bool, error) {
	job, err := p.LookupJob(ctx, q)
	return ownedJob(job, err, q.Username)
}
