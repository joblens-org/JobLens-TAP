# JobLens Go 合并 Phase 1 详细执行计划：基础层

> **For agentic workers:** REQUIRED SUB-SKILL: 使用 `superpowers:subagent-driven-development`（推荐）或 `superpowers:executing-plans` 逐任务执行。步骤用 `- [ ]` 跟踪。
> 上游方案：`docs/superpowers/plans/2026-09-18-joblens-go-merge.md` §6（Phase 1）。
> 代码仓库（执行时历史）：`/home/nowzycc/code/JobLens-TAP`（下称 `$TAP`）；Python 移植源：`/home/nowzycc/code/joblens_front/backend`（下称 `$PY`）。
> **v3.2 注**：Phase 1 已执行完成；Go 代码现位于 `/home/nowzycc/code/JobLensSpectra/backend/`，历史命令等价于 `cd backend && ...`。

**Goal:** 把 viz 的六个基础层（config / cluster / collectors / store / scheduler / auth）以 TDD 方式迁移进 Go 单体，每模块独立可测、可提交；不触碰 detail 管线与业务 API（Phase 2/3）。

**Architecture:** 全部作为 `internal/*` 新包或 TAP 现有包扩展；`store` 只读复用 Python 同一 SQLite 文件；`scheduler`/`auth` 通过 httptest 替身与真实副本来验证；每模块完成即提交，保持 `go test -race ./...` 全绿。

**Tech Stack:** Go 1.25 / modernc.org/sqlite（纯 Go）/ golang.org/x/crypto（scrypt）/ golang-jwt v5 或 go-oidc / goccy/go-yaml（TAP 已有间接依赖）/ httptest。

**前置状态（2026-09-18）**：P2-0 POC 已完成并提交（`StreamRawInProc`、共享 PIT、poc-stream、5 个脚本，提交 `a6e71a9..97ac3f8`）；本阶段不依赖 POC 代码，但复用其 fake/测试模式。

---

## 任务总览

| Task | 模块 | 交付 | 移植源 | 依赖 |
|---|---|---|---|---|
| 1 | config | `internal/config` 增加 `VizConfig` | `$PY/config/__init__.py` (369) | 无 |
| 2 | cluster | YAML mappings + `ResolveTags` | `$PY/clusters/*` (494) | T1 |
| 3 | collectors | `internal/collectors` 6 个 Transform | `$PY/collectors/*` (611) | T1 |
| 4 | store | `internal/store` SQLite 10 表 | `$PY/db/monitor_db.py`、`auth/state.py`、`auth/passwd.py` | T1 |
| 5 | scheduler | `internal/scheduler` Provider | `$PY/schedulers/*` (1,402) | T1,T2 |
| 6 | auth | session/OIDC/passwd/CSRF | `$PY/auth/*` (1,389) | T1,T4 |
| 7 | 验收 | 全量测试 + 互操作 + Phase 2 计划 | — | T1–T6 |

约定：每个 Task 的步骤均为「写失败测试 → 运行确认失败 → 实现 → 运行通过 → 提交」；提交信息已在各 Task 给出。

---

## Task 1: config（VizConfig 嵌套，不改 TAP 字段）

**Files:**
- Create: `$TAP/internal/config/viz.go`
- Modify: `$TAP/internal/config/config.go`（`Config` 增加 `Viz VizConfig`；`Load()` 解析）
- Test: `$TAP/internal/config/viz_test.go`

- [ ] **Step 1.1: 写失败测试**

```go
package config

import (
	"os"
	"testing"
	"time"
)

func TestVizConfigDefaultsAndOverrides(t *testing.T) {
	t.Setenv("JOBLENS_AUTH_MODE", "external_ticket")
	t.Setenv("JOBLENS_AUTH_COOKIE_SECURE", "false")
	t.Setenv("JOBLENS_AUTH_SESSION_TTL_SECONDS", "7200")
	t.Setenv("DB_PATH", "/tmp/viz-test.db")
	t.Setenv("JOBLENS_CONDOR_BACKEND", "restd")
	t.Setenv("HTCONDOR_RESTD_BASE_URL", "http://restd:9680")
	t.Setenv("SLURM_RESTD_BASE_URL", "http://slurm-restd:8080")
	t.Setenv("SLURM_API_VERSION", "v0.0.44")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.AuthMode != "external_ticket" {
		t.Fatalf("AuthMode=%q", cfg.Viz.AuthMode)
	}
	if cfg.Viz.CookieSecure {
		t.Fatal("CookieSecure should be false")
	}
	if cfg.Viz.SessionTTL != 2*time.Hour {
		t.Fatalf("SessionTTL=%v", cfg.Viz.SessionTTL)
	}
	if cfg.Viz.DBPath != "/tmp/viz-test.db" {
		t.Fatalf("DBPath=%q", cfg.Viz.DBPath)
	}
	if cfg.Viz.CondorRestdBaseURL != "http://restd:9680" || cfg.Viz.SlurmRestdBaseURL != "http://slurm-restd:8080" {
		t.Fatalf("restd urls wrong: %+v", cfg.Viz)
	}
	if cfg.Viz.SlurmAPIVersion != "v0.0.44" {
		t.Fatalf("SlurmAPIVersion=%q", cfg.Viz.SlurmAPIVersion)
	}
}

func TestVizConfigAuthModeValidation(t *testing.T) {
	t.Setenv("JOBLENS_AUTH_MODE", "disabled")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.AuthMode != "disabled" {
		t.Fatalf("AuthMode=%q", cfg.Viz.AuthMode)
	}
	_ = os.Unsetenv("JOBLENS_AUTH_MODE")
}
```

- [ ] **Step 1.2: 运行确认失败**

Run: `cd $TAP && go test ./internal/config -run TestViz -v`
Expected: FAIL — `cfg.Viz undefined`

- [ ] **Step 1.3: 实现 `internal/config/viz.go`**

```go
package config

import "time"

// VizConfig 可视化后端配置（前缀 JOBLENS_*，与 TAP_* 并存）。
type VizConfig struct {
	AuthMode            string        `env:"JOBLENS_AUTH_MODE" envDefault:"disabled"`
	AuthPublicBaseURL   string        `env:"JOBLENS_AUTH_PUBLIC_BASE_URL"`
	AuthLaunchURLTmpl   string        `env:"JOBLENS_AUTH_LAUNCH_URL_TEMPLATE"`
	AuthExchangeURL     string        `env:"JOBLENS_AUTH_EXCHANGE_URL"`
	UserGroupsSource    string        `env:"JOBLENS_AUTH_USER_GROUPS_SOURCE" envDefault:"http"`
	UserGroupsURL       string        `env:"JOBLENS_AUTH_USER_GROUPS_URL"`
	UserGroupsCommand   string        `env:"JOBLENS_AUTH_USER_GROUPS_COMMAND" envDefault:"id -Gn -- {username}"`
	AuthServiceName     string        `env:"JOBLENS_AUTH_SERVICE_NAME" envDefault:"joblens"`
	AuthServiceSecret   string        `env:"JOBLENS_AUTH_SERVICE_SECRET"`
	AuthRedirectParam   string        `env:"JOBLENS_AUTH_REDIRECT_PARAM_NAME" envDefault:"redirect"`
	CookieSecure        bool          `env:"JOBLENS_AUTH_COOKIE_SECURE" envDefault:"true"`
	SessionTTL          time.Duration `env:"JOBLENS_AUTH_SESSION_TTL_SECONDS" envDefault:"28800s"`
	AdminPassword       string        `env:"JOBLENS_ADMIN_PASSWORD"`

	OIDCIssuer       string        `env:"JOBLENS_AUTH_OIDC_ISSUER"`
	OIDCClientID     string        `env:"JOBLENS_AUTH_OIDC_CLIENT_ID"`
	OIDCClientSecret string        `env:"JOBLENS_AUTH_OIDC_CLIENT_SECRET"`
	OIDCRedirectURI  string        `env:"JOBLENS_AUTH_OIDC_REDIRECT_URI"`
	OIDCScopes       string        `env:"JOBLENS_AUTH_OIDC_SCOPES" envDefault:"openid profile"`
	OIDCAdminGroups  string        `env:"JOBLENS_AUTH_OIDC_ADMIN_GROUPS" envDefault:"[]"`
	OIDCTimeout      time.Duration `env:"JOBLENS_AUTH_OIDC_TIMEOUT" envDefault:"10s"`
	OIDCTLSVerify    bool          `env:"JOBLENS_AUTH_OIDC_TLS_VERIFY" envDefault:"true"`

	DBPath       string `env:"DB_PATH" envDefault:"/var/lib/fastink/joblens.db"`
	SQLiteDBPath string `env:"SQLITE_DB_PATH"`

	RegistryHost    string `env:"REGISTRY_HOST"`
	RegistryPort    string `env:"REGISTRY_PORT"`
	JoblensSvcHost  string `env:"JOBLENS_SERVICE_HOST"`
	JoblensSvcPort  string `env:"JOBLENS_SERVICE_PORT"`

	ClusterMappingsFile string `env:"CLUSTER_MAPPINGS_FILE"`
	ClusterMappings     string `env:"CLUSTER_MAPPINGS"`

	CondorBackend      string `env:"JOBLENS_CONDOR_BACKEND" envDefault:"restd"`
	CondorRestdBaseURL string `env:"HTCONDOR_RESTD_BASE_URL"`
	SlurmBackend       string `env:"JOBLENS_SLURM_BACKEND" envDefault:"restd"`
	SlurmRestdBaseURL  string `env:"SLURM_RESTD_BASE_URL"`
	SlurmAPIVersion    string `env:"SLURM_API_VERSION" envDefault:"v0.0.44"`

	ShareTTLHours      int    `env:"JOBLENS_SHARE_TTL_HOURS" envDefault:"168"`
	AgentTokenTTLHours int    `env:"JOBLENS_AGENT_TOKEN_TTL_HOURS" envDefault:"720"`
	PublicBaseURL      string `env:"JOBLENS_PUBLIC_BASE_URL"`

	TapBaseURL string `env:"TAP_BASE_URL"` // 过渡期对拍；Phase 3 后废弃
	TapTimeout int    `env:"TAP_TIMEOUT" envDefault:"10"`
}

// Normalize 填充派生默认值。
func (v *VizConfig) Normalize() {
	if v.SQLiteDBPath != "" {
		v.DBPath = v.SQLiteDBPath
	}
}
```

- [ ] **Step 1.4: `config.go` 接线**

在 `Config` 结构末尾加 `Viz VizConfig`；`Load()` 中 `env.Parse` 后调用 `cfg.Viz.Normalize()`。全量环境变量以 `$PY/config/__init__.py` 的 `get_*` 为清单核对（逐函数对表，缺项补进 `VizConfig`）。

**语义对齐要求（review 裁定，逐条落实并有测试）**：
- **默认值必须与 legacy 完全一致**（含 `DB_PATH` = `/var/lib/fastink/joblens.db`）：灰度期 Python 单写 / Go 只读需打开同一文件，默认值分叉即互操作失效。
- **正整数校验**：`JOBLENS_SHARE_TTL_HOURS`/`JOBLENS_AGENT_TOKEN_TTL_HOURS` 对齐 `_get_positive_int_env`（`<=0` 时 `Load()` 返回错误，fail-fast）。
- **空字符串 env 视为未设置**：回退 `envDefault`（对齐 legacy 对未配置/空值的处理）；非空非法值 `Load()` 报错（比 legacy 静默回退更严格，属有意差异，记录在案）。
- **字符串字段 TrimSpace**：对齐 legacy `.strip()`（URL 类先 `TrimSpace` 再 `TrimRight("/")`；`AuthRedirectParam` 去空白后为空则回退 `"redirect"`）。
- **bool 兼容 legacy 词表**：`1/true/yes` 均视为 true（caarlos0/env 默认仅 `strconv.ParseBool` 词表，需归一化处理）。

- [ ] **Step 1.5: 运行通过并提交**

Run: `cd $TAP && go test ./internal/config -v && go build ./...`
Expected: PASS

```bash
git add internal/config/viz.go internal/config/viz_test.go internal/config/config.go
git commit -m "feat(config): 合并 viz 配置（VizConfig 嵌套，TAP 字段不动）"
```

---

## Task 2: cluster（本地 YAML mappings + ResolveTags）

**Files:**
- Create: `$TAP/internal/cluster/mappings.go`、`tags.go`
- Modify: `$TAP/internal/cluster/manager.go`（新增只读访问辅助 `EnabledMetas() []*model.ClusterMeta` 供启动校验；**不改 `model.ClusterMeta` 既有字段语义**）
- Test: `$TAP/internal/cluster/tags_test.go`、`mappings_test.go`

移植源：`$PY/clusters/resolver.py`（mappings 合并、`resolve_tags`、`validate_cluster_mappings`）、`$PY/clusters/registry.py`（物理集群/标签查询）。

- [ ] **Step 2.1: 写失败测试（YAML 合并 + tag 展开）**

```go
package cluster

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joblens/tap/internal/model"
)

const sampleYAML = `
"cm01.ihep.ac.cn, schedd04.ihep.ac.cn":
  pool: cm01.ihep.ac.cn
  fallback_schedd: scheduler@schedd06.ihep.ac.cn
  group_schedd_map:
    lhaaso: scheduler@schedd07.ihep.ac.cn
    juno: scheduler@schedd12.ihep.ac.cn
pvm069.ihep.ac.cn:
  pool: pvm069.ihep.ac.cn
  fallback_schedd: scheduler@pvm069.ihep.ac.cn
slurm_cluster_2:
  slurm_conf: slurm_config/ihep_slurm.conf
`

func condorMeta(tags ...string) *model.ClusterMeta {
	return &model.ClusterMeta{Name: "cm01.ihep.ac.cn, schedd04.ihep.ac.cn", Type: "condor", Tags: tags, Enabled: true}
}

func TestResolveTagsCondorSemantics(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "mappings.yaml")
	if err := os.WriteFile(p, []byte(sampleYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadMappings(p)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := m.Entry("cm01.ihep.ac.cn, schedd04.ihep.ac.cn")
	if !ok {
		t.Fatal("entry missing")
	}
	meta := condorMeta("scheduler@schedd12.ihep.ac.cn", "scheduler@schedd07.ihep.ac.cn")

	// 1) 命中用户组 → group_schedd_map 对应 schedd（去重、确定性顺序）
	if got := ResolveTags(meta, entry, []string{"juno"}); len(got) != 1 || got[0] != "scheduler@schedd12.ihep.ac.cn" {
		t.Fatalf("group match tags=%v", got)
	}
	// 2) 无用户组 → fallback_schedd
	if got := ResolveTags(meta, entry, nil); len(got) != 1 || got[0] != "scheduler@schedd06.ihep.ac.cn" {
		t.Fatalf("fallback tags=%v", got)
	}
	// 3) 用户组全不匹配 → fallback_schedd
	if got := ResolveTags(meta, entry, []string{"no-such-group"}); len(got) != 1 || got[0] != "scheduler@schedd06.ihep.ac.cn" {
		t.Fatalf("unmatched group tags=%v", got)
	}
	// 4) 无 fallback 且无匹配 → scheme tags 原样
	noFallback := MappingEntry{GroupScheddMap: map[string]string{"other": "scheduler@x"}}
	if got := ResolveTags(meta, noFallback, nil); len(got) != 2 {
		t.Fatalf("scheme tags fallback=%v", got)
	}
	// 5) slurm → scheme tags 原样
	slurm := &model.ClusterMeta{Name: "IHEPSlurm", Type: "slurm", Tags: []string{"t1"}, Enabled: true}
	if got := ResolveTags(slurm, MappingEntry{}, nil); len(got) != 1 || got[0] != "t1" {
		t.Fatalf("slurm tags=%v", got)
	}
}

func TestValidateMappingsRequiredFields(t *testing.T) {
	m, err := LoadMappingsFromBytes([]byte(sampleYAML))
	if err != nil {
		t.Fatal(err)
	}
	// enabled 集群缺 mappings 条目 → 报错
	if err := m.Validate([]*model.ClusterMeta{{Name: "no-such-cluster", Type: "condor", Enabled: true}}); err == nil {
		t.Fatal("expected error for cluster missing mapping entry")
	}
	// condor 缺 pool → 报错
	noPool := &Mappings{entries: map[string]MappingEntry{"c": {FallbackSchedd: "s"}}}
	if err := noPool.Validate([]*model.ClusterMeta{{Name: "c", Type: "condor", Enabled: true}}); err == nil {
		t.Fatal("expected error for condor missing pool")
	}
	// slurm 缺 slurm_conf → 报错
	noConf := &Mappings{entries: map[string]MappingEntry{"s": {}}}
	if err := noConf.Validate([]*model.ClusterMeta{{Name: "s", Type: "slurm", Enabled: true}}); err == nil {
		t.Fatal("expected error for slurm missing slurm_conf")
	}
	// disabled 集群跳过校验
	if err := m.Validate([]*model.ClusterMeta{{Name: "disabled-cluster", Type: "condor", Enabled: false}}); err != nil {
		t.Fatalf("disabled cluster should be skipped: %v", err)
	}
}
```

- [ ] **Step 2.2: 运行确认失败**

Run: `cd $TAP && go test ./internal/cluster -run TestLoadMappings -v`
Expected: FAIL — `LoadMappings undefined`

- [ ] **Step 2.3: 实现 `mappings.go` / `tags.go`**

```go
// mappings.go —— 对齐 $PY/clusters/resolver.py 的 CLUSTER_MAPPINGS 结构（顶层 map）
type MappingEntry struct {
	Pool           string            `yaml:"pool"`
	FallbackSchedd string            `yaml:"fallback_schedd"`
	GroupScheddMap map[string]string `yaml:"group_schedd_map"`
	SlurmConf      string            `yaml:"slurm_conf"`
}
type Mappings struct {
	entries map[string]MappingEntry
}

func LoadMappings(path string) (*Mappings, error)
func LoadMappingsFromBytes(data []byte) (*Mappings, error) // CLUSTER_MAPPINGS 内联 YAML
func (m *Mappings) Entry(clusterName string) (MappingEntry, bool)
func (m *Mappings) Validate(clusters []*model.ClusterMeta) error

// tags.go —— 对齐 $PY/clusters/resolver.py:265-298 resolve_tags
func ResolveTags(meta *model.ClusterMeta, entry MappingEntry, userGroups []string) []string
```

- `ResolveTags`（condor）：用户组命中 `group_schedd_map` → 对应 schedd 去重（**排序保证确定性**；Python 用 set 顺序不稳）；无用户组/无 group_schedd_map/组全不匹配 → `fallback_schedd`；再回退 `scheme.tags`。slurm：直接返回 `scheme.tags`。
- `Validate`（**正向**，对齐 `$PY/clusters/resolver.py:217-262 validate_cluster_mappings`）：遍历 enabled 集群 —— mappings 必须有条目；condor 需 `pool` 非空且（`group_schedd_map` 非空 或 `fallback_schedd` 非空）；slurm 需 `slurm_conf` 非空；未知 type 报错；错误聚合后返回。disabled 集群跳过。
- `slurm_conf` 相对路径：按 `PACKAGE_DIR`（缺省 cwd）解析为绝对路径，对齐 Python。
- 启动接线：`cmd/tap` 与未来 `cmd/joblens` 在 `clusterMgr.InitialFetch` 后调用 `Validate`；`CLUSTER_MAPPINGS`（内联 YAML）与 `CLUSTER_MAPPINGS_FILE` 二选一，后者优先。

- [ ] **Step 2.4: 运行通过并提交**

Run: `cd $TAP && go test ./internal/cluster -v`
Expected: PASS

```bash
git add internal/cluster/mappings.go internal/cluster/tags.go internal/cluster/*_test.go internal/cluster/manager.go
git commit -m "feat(cluster): 本地 YAML mappings 与 tag 解析（对齐 resolver.py）"
```

---

## Task 3: collectors（6 个 Transform 插件）

**Files:**
- Create: `$TAP/internal/collectors/collectors.go`（接口与注册表）、`direct.go`、`sum_connections.go`、`new_io.go`、`io_latency.go`、`fsmeta.go`、`gpu_summary.go`
- Test: `$TAP/internal/collectors/collectors_test.go`（逐算法数值用例）

移植源：`$PY/collectors/base.py`（`Transform` 协议与实现，行号对应：Direct 54、SumConnections 76、NewIo 102、IoLatency 190、FsMeta 212、GpuSummary 306）、`$PY/collectors/registry.py`（COLLECTOR_REGISTRY outputs）、`$PY/services/detail_fields.py`（FIELDS）。

**决策**：viz 的采集器定义（outputs/字段）先落在 Go 代码（`internal/collectors`），TAP 的 `collector-registry.json` 继续只管理查询别名；两者合并留待 Phase 3 统一评估。

- [ ] **Step 3.1: 写失败测试（以 NewIo 与 Direct 为先）**

> **结构警示（2026-09-18 执行修正）**：断言按移植权威源 `base.py` 的 `Finalize` 返回结构（`{"timestamp": [...], "value": ...}` 时序）编写。早期草案的三个测试曾误写为平铺标量 / `points` 列表结构，与权威源冲突，已修正。

```go
package collectors

import "testing"

func TestDirectTransformScale(t *testing.T) {
	tr := DirectTransform{Source: "cpuPercent", Scale: 1}
	acc := tr.Init()
	tr.Accumulate(acc, "2026-09-17T10:00:00+08:00", nil, map[string]any{"cpuPercent": 12.5})
	got := tr.Finalize(acc)
	// base.py DirectTransform.finalize 返回 {"timestamp": [...], "value": [...]}
	vals, _ := got["value"].([]any)
	ts, _ := got["timestamp"].([]any)
	if len(vals) != 1 || vals[0] != 12.5 || len(ts) != 1 || ts[0] != "2026-09-17T10:00:00+08:00" {
		t.Fatalf("out=%v", got)
	}
}

func TestNewIoTransformAscendingAndTotals(t *testing.T) {
	tr := NewIoTransform{}
	acc := tr.Init()
	tr.Accumulate(acc, "t2", map[string]any{"job_total": map[string]any{"rchar": 200, "wchar": 20}}, nil)
	tr.Accumulate(acc, "t1", map[string]any{"job_total": map[string]any{"rchar": 100, "wchar": 10}}, nil)
	out := tr.Finalize(acc)
	// 输入降序（t2 先）→ finalize 原地反转后升序
	ts, _ := out["timestamp"].([]any)
	if len(ts) != 2 || ts[0] != "t1" || ts[1] != "t2" {
		t.Fatalf("not ascending: %v", out["timestamp"])
	}
	value, _ := out["value"].(map[string]any)
	readTotal, _ := value["read_bytes_total"].([]any)
	if len(readTotal) != 2 || readTotal[0] != 100 || readTotal[1] != 200 {
		t.Fatalf("read_bytes_total=%v", value["read_bytes_total"])
	}
}

func TestSumConnectionsTransform(t *testing.T) {
	tr := SumConnectionsTransform{Fields: []string{"send_rate", "recv_rate"}}
	acc := tr.Init()
	summary := map[string]any{"connections": []any{
		map[string]any{"send_rate": 1.5, "recv_rate": 2.5},
		map[string]any{"send_rate": 0.5, "recv_rate": 1.0},
	}}
	tr.Accumulate(acc, "t1", nil, summary)
	out := tr.Finalize(acc)
	value, _ := out["value"].(map[string]any)
	send, _ := value["send_rate"].([]any)
	recv, _ := value["recv_rate"].([]any)
	if len(send) != 1 || send[0] != 2.0 || len(recv) != 1 || recv[0] != 3.5 {
		t.Fatalf("value=%v", value)
	}
}
```

- [ ] **Step 3.2: 运行确认失败**

Run: `cd $TAP && go test ./internal/collectors -v`
Expected: FAIL — package/类型未定义

- [ ] **Step 3.3: 实现接口与注册表**

```go
package collectors

type Transform interface {
	Init() map[string]any
	Accumulate(acc map[string]any, t string, data, summary map[string]any)
	Finalize(acc map[string]any) map[string]any
}

type OutputDef struct {
	Key    string
	Fields []string
}
type CollectorDef struct {
	ID      string
	Outputs []OutputDef
	// transforms: outputKey -> Transform
	Transforms map[string]Transform
}

var Registry = map[string]CollectorDef{}

func register(def CollectorDef) { Registry[def.ID] = def }
func init() { registerCpumem(); registerNet(); registerGpu(); registerNewIO(); registerFsMeta() }
```

- [ ] **Step 3.4: 逐算法移植（顺序：Direct → SumConnections → NewIo → IoLatency → FsMeta → GpuSummary）**

每个算法一个文件 + 对应测试组（从 `$PY` 的同名实现逐字段对齐；对浮点比较用 `1e-9` 容差）。FsMeta 的"按操作名与 pid 分组 + finalize 转升序"与 GpuSummary 的 `nil` 返回语义（无设备）必须保留。

- [ ] **Step 3.5: 全量运行并提交**

Run: `cd $TAP && go test ./internal/collectors -v -count=1`
Expected: 6 组用例全部 PASS

```bash
git add internal/collectors
git commit -m "feat(collectors): 迁移 6 个 Transform 插件（对齐 base.py）"
```

---

## Task 4: store（SQLite 10 表 + 双向互操作）

**Files:**
- Create: `$TAP/internal/store/store.go`、`schema.sql`、`records.go`、`dashboards.go`、`tokens.go`、`users.go`
- Test: `$TAP/internal/store/store_test.go`、`interop_test.go`

移植源：`$PY/db/monitor_db.py`（DDL 与方法）、`$PY/auth/state.py:153-197`（sessions/login_states/oidc_states）、`$PY/auth/passwd.py:119-155`（auth_users/auth_access_codes/auth_login_throttle）。

- [ ] **Step 4.1: 添加依赖并写 DDL**

```bash
cd $TAP && go get modernc.org/sqlite && go mod tidy
```

`schema.sql`：**原样复制** Python 的 10 张表 DDL（`job_monitor_records` 含 `cluster_name`/`user_groups` 迁移列；`joblens_sessions`、`joblens_login_states`、`joblens_oidc_states`、`joblens_dashboards`、`share_tokens`、`agent_tokens`、`auth_users`、`auth_access_codes`、`auth_login_throttle`）与索引。

- [ ] **Step 4.2: 写失败测试（打开既有 DB 只读校验 + 写入）**

```go
package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenExistingPythonDB(t *testing.T) {
	// 由 legacy Python 环境生成的测试 DB（见 Step 4.5）
	dbPath := filepath.Join("testdata", "python-seeded.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recs, err := s.GetUserRecords(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].JobID != "73992885.0" {
		t.Fatalf("records=%+v", recs)
	}
}

func TestAddRecordIdempotent(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	rec := Record{Owner: "alice", JobID: "1.0", ClusterName: "c1"}
	id1, err := s.AddRecord(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s.AddRecord(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 {
		t.Fatalf("not idempotent: %d vs %d", id1, id2)
	}
}
```

- [ ] **Step 4.3: 实现 `store.go` 与各 repo**

```go
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}
```

方法清单（逐一对照 Python 保持 SQL 语义，写路径用 `BEGIN IMMEDIATE`）：
- `AddRecord`（幂等：owner+jobId+cluster_name 存在则返回既有 id）、`GetRecordByJobID`、`GetUserRecords`、`GetRecordByID`、`GetAllRecords`
- `CreateShareToken`、`GetShareTokenByToken`、`TouchShareToken`
- `UpsertAgentToken`、`GetAgentToken`、`GetAgentTokenByToken`、`TouchAgentToken`、`RevokeAgentToken`
- `GetDashboard`、`UpsertDashboard`、`DeleteDashboard`、`ListDashboards`
- `CreateSession`、`GetSession`、`DeleteSession`、`GetCSRFToken`、`ValidateCSRF`、`CreateLoginState`、`ConsumeLoginState`、`CreateOIDCState`、`ConsumeOIDCState`
- `GetUserByUsername`、`UpsertUser`、`CreateAccessCode`、`ListAccessCodes`、`RevokeAccessCode`、`ThrottleFail` / `ThrottleReset` / `IsLocked`

- [ ] **Step 4.4: 运行 store 单测**

Run: `cd $TAP && go test ./internal/store -v -count=1`
Expected: PASS

- [ ] **Step 4.5: 生成互操作夹具（双向）**

```bash
# Python 侧写库（legacy 目录，独立 DB）
cd /home/nowzycc/code/joblens_front/backend && python3 -c "
from db.monitor_db import JobLensMonitorDB
db = JobLensMonitorDB('/tmp/interop.db')
db.add_record({'owner':'alice','jobId':'73992885.0','cluster_name':'c1'})
"
cp /tmp/interop.db $TAP/internal/store/testdata/python-seeded.db

# Go 写 → Python 读
cd $TAP && go test ./internal/store -run TestAddRecordIdempotent
cd /home/nowzycc/code/joblens_front/backend && python3 -c "
from db.monitor_db import JobLensMonitorDB
db = JobLensMonitorDB('$TAP/internal/store/testdata/go-written.db')
print(db.get_user_records('bob'))
"
```

- [ ] **Step 4.6: 提交**

```bash
git add internal/store go.mod go.sum
git commit -m "feat(store): SQLite 元数据层（10 表 DDL 原样复用 + 双向互操作）"
```

---

## Task 5: scheduler（Provider + RESTD 实现）

**Files:**
- Create: `$TAP/internal/scheduler/provider.go`、`factory.go`、`restd_condor.go`、`restd_slurm.go`、`cli.go`
- Test: `$TAP/internal/scheduler/restd_condor_test.go`、`restd_slurm_test.go`、`factory_test.go`

移植源：`$PY/schedulers/factory.py`（Provider 选择）、`htc_restd_jobs.py`（343）、`slurm_restd_jobs.py`（239）、`htc_jobs.py`（444）、`slurm_jobs.py`（295）。

- [ ] **Step 5.1: 写失败测试（RESTD 字段映射）**

```go
package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCondorRestdGetUserJobs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 对齐 htc_restd_jobs.py:250：schedd 是路径段
		if r.URL.Path != "/v1/jobs/schedd10.ihep.ac.cn" {
			http.NotFound(w, r)
			return
		}
		// 对齐 htc_restd_jobs.py:144：顶层数组 + classad 嵌套 + 全小写字段
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"classad": map[string]any{
				"clusterid": 73992885, "procid": 0, "owner": "wzycc",
				"jobstatus": 2, "qdate": 1789600000, "remotehost": "lhws207.ihep.ac.cn",
			},
		}})
	}))
	defer srv.Close()

	p := NewCondorRestdProvider(srv.URL, "schedd10.ihep.ac.cn", nil)
	jobs, err := p.GetUserJobs(context.Background(), Query{Username: "wzycc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].JobID != "73992885.0" || jobs[0].Status != "RUNNING" {
		t.Fatalf("jobs=%+v", jobs)
	}
}
```

- [ ] **Step 5.2: 运行确认失败**

Run: `cd $TAP && go test ./internal/scheduler -v`
Expected: FAIL — 包不存在

- [ ] **Step 5.3: 实现接口与 factory**

```go
package scheduler

type Job struct {
	JobID     string
	Owner     string
	Status    string
	QueueTime string
	Host      string
	Raw       map[string]any
}

type Query struct {
	Username   string
	UserGroups []string
	JobID      string
}

type Provider interface {
	GetUserJobs(ctx context.Context, q Query) ([]Job, error)
	JobExists(ctx context.Context, q Query) (bool, error)
	Name() string
}

func NewProvider(cfg *config.VizConfig, clusterType string) (Provider, error) {
	switch clusterType {
	case "condor":
		if cfg.CondorBackend == "restd" {
			return NewCondorRestdProvider(cfg.CondorRestdBaseURL, "", nil), nil
		}
		return NewCondorCLIProvider(), nil
	case "slurm":
		if cfg.SlurmBackend == "restd" {
			return NewSlurmRestdProvider(cfg.SlurmRestdBaseURL, cfg.SlurmAPIVersion, ""), nil
		}
		return NewSlurmCLIProvider(), nil
	}
	return nil, fmt.Errorf("unsupported cluster type %q", clusterType)
}
```

- [ ] **Step 5.4: 实现两个 RESTD provider（字段映射逐条对齐 Python）**

关键映射（**以 `htc_restd_jobs.py` / `slurm_restd_jobs.py` 为准**；2026-09-18 执行修正——早期草案的 `/jobs` + CamelCase + 小写状态 + RFC3339 均与 legacy 不符，已作废）：
- **请求**：Condor `GET {base}/v1/jobs/{schedd}`（schedd 为路径段，`htc_restd_jobs.py:250`），params `pool`/`constraint`/`projection`（:136-140）；响应**顶层数组** + `job["classad"]` 嵌套 + **全小写字段**（:144, :70-103）。Slurm `GET {base}/slurm/{version}/jobs`（`slurm_restd_jobs.py:107`），**裸 GET 无认证头**（:106-108）
- **状态字符串（大写，对外契约）**：Condor `1→IDLE / 2→RUNNING / 5→HOLDING / 其他→OTHER`（:33-41）；Slurm `PENDING→IDLE / RUNNING→RUNNING / SUSPENDED|COMPLETING→HOLDING / 其他→OTHER`（:49-58）。消费方 `services/job_query.py:143-148` 与前端筛选器/判定均为大写
- `JobID = "<clusterid>.<procid>"`；时间用 `_ts_to_shanghai` 的 `"%Y-%m-%d %H:%M:%S"` 上海格式（:44-59），0/缺失 → ""
- `JobNodeList` 仅 RUNNING 有值、`jobStartTime` 仅 RUNNING|HOLDING、`holdReason` 仅 HOLDING（:73-88）
- 用户过滤：`Owner` 精确匹配（服务端 constraint，:138）；**user_groups 不参与作业过滤**（仅由上层 `cluster.ResolveTags` 选 schedd）

- [ ] **Step 5.5: CLI provider（`os/exec`，默认关闭路径的回归）**

`CondorCLIProvider` 执行 `condor_q -json <user> [-name schedd] [-pool pool]`；`SlurmCLIProvider` 执行 `squeue --json -u <user> [-j jobid] [--cluster tag]`（参数与 Python `htc_jobs.py`/`slurm_jobs.py` 对齐，含 `SLURM_CONF` 环境注入）；**schedd/pool/cluster/slurmConf 必须可注入**（导出 `With*` 选项或构造参数——legacy 由 ClusterConfig 注入：`htc_jobs.py:186-189`、`slurm_jobs.py:112-122`）；单测用可注入的 `execCommand` 变量替换。`JobExists` 对齐 legacy（Condor 用 constraint 形态 :163-171；Slurm `/job/<id>` 404→false 且不校验用户）。

- [ ] **Step 5.6: 运行通过并提交**

Run: `cd $TAP && go test ./internal/scheduler -v -count=1`
Expected: PASS

```bash
git add internal/scheduler
git commit -m "feat(scheduler): Condor/Slurm Provider（RESTD + CLI 开关）"
```

---

## Task 6: auth（session/OIDC/passwd/CSRF）

**Files:**
- Create: `$TAP/internal/auth/session.go`、`oidc.go`、`passwd.go`、`csrf.go`、`cookies.go`
- Test: `$TAP/internal/auth/*_test.go`（含 scrypt 回放与安全用例）

移植源：`$PY/auth/state.py`（453）、`oidc.py`（187）、`passwd.py`（500）、`routes.py`（249）的行为与安全约束。

- [ ] **Step 6.1: 写失败测试（scrypt 兼容 + session + CSRF）**

```go
package auth

import (
	"context"
	"path/filepath"
	"testing"
)

// 固定向量：由 Python 生成（见 Step 6.6），必须与 Python verify_password 互认
const pythonScryptHash = "scrypt$16384$8$1$<salt_b64>$<hash_b64>"

func TestScryptVerifyAgainstPythonHash(t *testing.T) {
	ok, err := VerifyPassword("correct horse battery staple", pythonScryptHash)
	if err != nil || !ok {
		t.Fatalf("verify failed: ok=%v err=%v", ok, err)
	}
	bad, err := VerifyPassword("wrong", pythonScryptHash)
	if err != nil || bad {
		t.Fatalf("wrong password accepted: ok=%v err=%v", bad, err)
	}
}

func TestHashFormatRoundTrip(t *testing.T) {
	h, err := HashPassword("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	ok, err := VerifyPassword("s3cret", h)
	if err != nil || !ok {
		t.Fatalf("roundtrip failed: %v %v", ok, err)
	}
}

func TestSessionLifecycleAndCSRF(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	user := User{Username: "alice", Permissions: []string{"user"}, Groups: []string{"g1"}}
	sid, csrf, err := s.CreateSession(ctx, user, TTL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetUser(ctx, sid)
	if err != nil || got.Username != "alice" {
		t.Fatalf("get user: %+v %v", got, err)
	}
	if !s.ValidateCSRF(ctx, sid, csrf) {
		t.Fatal("csrf should validate")
	}
	if s.ValidateCSRF(ctx, sid, "forged") {
		t.Fatal("forged csrf accepted")
	}
}
```

- [ ] **Step 6.2: 运行确认失败**

Run: `cd $TAP && go test ./internal/auth -v`
Expected: FAIL — 包不存在

- [ ] **Step 6.3: 实现 scrypt（严格兼容 Python 格式）**

```go
const (
	scryptN = 1 << 14
	scryptR = 8
	scryptP = 1
	scryptDKLen = 32
	saltLen = 16
)

func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, scryptDKLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("scrypt$%d$%d$%d$%s$%s", scryptN, scryptR, scryptP,
		base64.StdEncoding.EncodeToString(salt), base64.StdEncoding.EncodeToString(dk)), nil
}

func VerifyPassword(password, stored string) (bool, error)
```

- [ ] **Step 6.4: 实现 session store / CSRF / cookie 常量**

- cookie 名：`__Host-joblens_session`（生产 Secure）与开发 fallback（对齐 `state.py` 的 `SESSION_COOKIE_NAME` 与 CSRF cookie 语义）
- 表复用 Task 4 的 `joblens_sessions`/`joblens_login_states`/`joblens_oidc_states`
- CSRF：`hmac.Equal` 恒时比较；登录/退出/写操作校验
- 登录状态与 OIDC state：一次性消费（`Consume*` 用事务保证只成功一次）

- [ ] **Step 6.5: 实现 OIDC（discovery + PKCE S256 + RS256 验签）**

```go
func (c *OIDCClient) AuthCodeURL(state, nonce, codeChallenge string) string
func (c *OIDCClient) Exchange(ctx context.Context, code, codeVerifier string) (*TokenClaims, error)
```

- discovery：`/.well-known/openid-configuration`（缓存 TTL）
- JWKS：缓存 + 按 `kid` 选择；RS256 验签 + `iss`/`aud`/`exp`/`nonce` 校验（golang-jwt v5）
- PKCE：S256（`sha256(verifier)` → base64url）
- 测试：httptest 提供 discovery/JWKS/Token 端点；签名密钥临时生成；覆盖错签发者/过期/nonce 不符等拒绝路径

- [ ] **Step 6.6: 生成 Python scrypt 向量并填入测试**

```bash
cd /home/nowzycc/code/joblens_front/backend && python3 -c "
from auth.passwd import hash_password
print(hash_password('correct horse battery staple'))
"
```

把输出填入 Step 6.1 的 `pythonScryptHash`，并再跑一次测试确认互认。

- [ ] **Step 6.7: 安全用例（必测）**

- 开放重定向：login 后 `next` 仅允许站内路径（`/` 开头且拒绝 `//host`）
- session 过期与删除
- access code：仅存哈希、revoke 后失效、过期失效
- throttle：连续失败锁定与解锁
- user_groups admin 越权防护（session 与 target_username 的关系）

- [ ] **Step 6.8: 运行通过并提交**

Run: `cd $TAP && go test ./internal/auth -v -count=1 && go test -race ./internal/auth`
Expected: PASS

```bash
git add internal/auth go.mod go.sum
git commit -m "feat(auth): session/OIDC/passwd/CSRF（scrypt 与 Python 互认）"
```

---

## Task 7: Phase 1 验收

- [ ] **Step 7.1: 全量回归**

Run: `cd $TAP && go vet ./... && go test -race -short ./...`
Expected: 全绿；无数据竞争

- [ ] **Step 7.2: 互操作与夹具归位**

- SQLite 双向读写（Task 4）通过；scrypt 回放（Task 6）通过
- `testdata/python-seeded.db` 纳入仓库（<1MB）；凭据类文件不入库

- [ ] **Step 7.3: 文档与勾选**

- 在 `docs/superpowers/plans/2026-09-18-joblens-go-merge.md` §6 勾选完成项
- 产出 Phase 2 执行计划（`2026-09-18-joblens-go-merge-phase2.md`：detail 逐文件 + 并发分页/预取 + 长窗口字节预算替代）

- [ ] **Step 7.4: 提交**

```bash
git add -A ':!*.db-wal' ':!*.db-shm'
git commit -m "chore(phase1): 验收与文档回填"
```

---

## 自检清单（全部 Task 完成后逐项打勾）

- [ ] `go test -race -short ./...` 全绿；无新增第三方依赖超出批准清单（modernc.org/sqlite、x/crypto、golang-jwt v5）
- [ ] Python 侧关键行为逐条对照：config env 全量、tag 展开、6 个 Transform 数值、SQLite 方法语义、RESTD 字段映射、scrypt 格式与 session/CSRF 安全用例
- [ ] 未触碰 TAP 现有对外行为（handler/既有测试零改动）
- [ ] 未修改前端仓库 `joblens_front` 的前端代码；未提交其未跟踪改动
- [ ] 全部提交为小步、可回滚；每模块单独提交
