// viz.go 可视化后端（Viz）配置：环境变量与默认值以
// legacy/backend/config/__init__.py 的 35 个 get_* 为权威逐一对表移植。
package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// legacyBool 对齐 legacy 的宽松 bool 词表：strip+lower 后属于 {"1","true","yes"}
// 为 true，其余值（含空、0、false、no 及任意非法词）一律 false，不报错
// （legacy 用 in {...} 判断，无 ParseBool 的严格报错）。
type legacyBool bool

// UnmarshalText 实现 encoding.TextUnmarshaler，供 caarlos0/env 解析
// （envDefault 值同样走此路径）。
func (b *legacyBool) UnmarshalText(text []byte) error {
	switch strings.ToLower(strings.TrimSpace(string(text))) {
	case "1", "true", "yes":
		*b = true
	default:
		*b = false
	}
	return nil
}

// VizConfig 可视化后端配置（JOBLENS_* 等前缀，与 TAP_* 并存，互不影响）。
type VizConfig struct {
	// ---- 认证（对应 legacy get_auth_* / get_admin_password）----
	AuthMode          string     `env:"JOBLENS_AUTH_MODE" envDefault:"disabled"` // disabled|dev|external_ticket|legacy_compat|oidc|passwd
	AuthPublicBaseURL string     `env:"JOBLENS_AUTH_PUBLIC_BASE_URL" envDefault:"http://localhost:8000"`
	AuthLaunchURLTmpl string     `env:"JOBLENS_AUTH_LAUNCH_URL_TEMPLATE"` // external_ticket/legacy_compat 模式必填
	AuthExchangeURL   string     `env:"JOBLENS_AUTH_EXCHANGE_URL"`
	UserGroupsSource  string     `env:"JOBLENS_AUTH_USER_GROUPS_SOURCE" envDefault:"http"` // http|linux
	UserGroupsURL     string     `env:"JOBLENS_AUTH_USER_GROUPS_URL"`
	UserGroupsCommand string     `env:"JOBLENS_AUTH_USER_GROUPS_COMMAND" envDefault:"id -Gn -- {username}"` // shlex 模板
	AuthServiceName   string     `env:"JOBLENS_AUTH_SERVICE_NAME" envDefault:"joblens"`
	AuthServiceSecret string     `env:"JOBLENS_AUTH_SERVICE_SECRET"`
	AuthRedirectParam string     `env:"JOBLENS_AUTH_REDIRECT_PARAM_NAME" envDefault:"redirect"` // 去空白后为空回退 redirect
	CookieSecure      legacyBool `env:"JOBLENS_AUTH_COOKIE_SECURE" envDefault:"true"`           // __Host- 前缀要求 Secure；本地 HTTP 设 false
	AdminPassword     string     `env:"JOBLENS_ADMIN_PASSWORD"`                                 // passwd 模式首启初始密码

	// 会话 TTL：legacy 单位为纯秒数（int），time.Duration 无法直接解析无单位数字，
	// 经 SessionTTLSeconds 中转、由 Normalize 换算成 SessionTTL。
	SessionTTLSeconds int `env:"JOBLENS_AUTH_SESSION_TTL_SECONDS" envDefault:"28800"`
	SessionTTL        time.Duration

	// ---- OIDC（oidc 模式：public client + PKCE，legacy 不管理 client_secret）----
	OIDCIssuer         string `env:"JOBLENS_AUTH_OIDC_ISSUER"` // 尾部 "/" 会被去除
	OIDCClientID       string `env:"JOBLENS_AUTH_OIDC_CLIENT_ID"`
	OIDCClientSecret   string `env:"JOBLENS_AUTH_OIDC_CLIENT_SECRET"` // brief 要求保留；legacy 不读取
	OIDCRedirectURI    string `env:"JOBLENS_AUTH_OIDC_REDIRECT_URI"`
	OIDCScopes         string `env:"JOBLENS_AUTH_OIDC_SCOPES" envDefault:"openid profile"`
	OIDCAdminGroups    string `env:"JOBLENS_AUTH_OIDC_ADMIN_GROUPS" envDefault:"[]"` // JSON 数组字符串
	OIDCTimeoutSeconds int    `env:"JOBLENS_AUTH_OIDC_TIMEOUT" envDefault:"10"`      // 秒，同 SessionTTL 中转
	OIDCTimeout        time.Duration
	OIDCTLSVerify      legacyBool `env:"JOBLENS_AUTH_OIDC_TLS_VERIFY" envDefault:"true"`

	// ---- 存储（对应 legacy get_db_path）----
	// 默认值必须与 legacy 一致：灰度期 Python 单写 / Go 只读打开同一文件，分叉即互操作失效
	DBPath       string `env:"DB_PATH" envDefault:"/var/lib/fastink/joblens.db"`
	SQLiteDBPath string `env:"SQLITE_DB_PATH"` // 兼容别名：设置时在 Normalize 覆盖 DB_PATH

	// ---- Registry / JobLens 服务发现 ----
	RegistryHost        string `env:"REGISTRY_HOST" envDefault:"http://192.168.82.47"`
	RegistryPort        string `env:"REGISTRY_PORT" envDefault:"8080"`
	RegistryServicesURL string `env:"REGISTRY_SERVICES_URL"` // 反代形态完整 URL；未设时由 host:port 拼 /services
	JoblensSvcHost      string `env:"JOBLENS_SERVICE_HOST" envDefault:"http://192.168.82.47"`
	JoblensSvcPort      string `env:"JOBLENS_SERVICE_PORT" envDefault:"8000"`

	// ---- 集群映射 / 隐藏集群 / 包目录 ----
	ClusterMappingsFile string   `env:"CLUSTER_MAPPINGS_FILE"`            // YAML 文件优先于 ClusterMappings
	ClusterMappings     string   `env:"CLUSTER_MAPPINGS" envDefault:"{}"` // JSON 对象字符串
	HiddenClusters      []string `env:"JOBLENS_HIDDEN_CLUSTERS"`          // 逗号分隔；同时匹配 cluster_name 与 alias
	PackageDir          string   `env:"PACKAGE_DIR"`                      // 为空时 Normalize 取当前工作目录

	// ---- 调度器后端（对应 get_condor_backend / get_slurm_backend 等）----
	CondorBackend      string `env:"JOBLENS_CONDOR_BACKEND" envDefault:"restd"` // restd|command；无效值 Normalize 降级 command
	CondorRestdBaseURL string `env:"HTCONDOR_RESTD_BASE_URL" envDefault:"http://htcondor-restd:9680"`
	SlurmBackend       string `env:"JOBLENS_SLURM_BACKEND" envDefault:"restd"` // restd|command；无效值 Normalize 降级 command
	SlurmRestdBaseURL  string `env:"SLURM_RESTD_BASE_URL" envDefault:"http://slurm-restd:8080"`
	SlurmAPIVersion    string `env:"SLURM_API_VERSION" envDefault:"v0.0.44"`

	// ---- 查询 / 可见性缓存 TTL（秒；<=0 禁用）----
	JobQueryCacheTTL int `env:"JOBLENS_JOB_QUERY_CACHE_TTL" envDefault:"20"`
	// VisibilityCacheTTL 默认 90s：须显著大于前端 30s 轮询周期，否则每轮轮询
	// 缓存恰好过期、退化为全量冷探测（30s==30s 的节律错配）；数据面授权判定
	// 的滞后上限即该 TTL，属主内可见性不放大。
	VisibilityCacheTTL int `env:"JOBLENS_VISIBILITY_CACHE_TTL" envDefault:"90"`

	// ---- 就绪探针（/ready）----
	// 超时限制单次依赖检查总时长；缓存避免高频探针放大上游故障。
	ReadyTimeoutSeconds  int `env:"JOBLENS_READY_TIMEOUT" envDefault:"3"`
	ReadyCacheTTLSeconds int `env:"JOBLENS_READY_CACHE_TTL" envDefault:"5"`
	ReadyTimeout         time.Duration
	ReadyCacheTTL        time.Duration

	// ---- 详情流单层预算与准入（对应 legacy tap/stream_config.py StreamSettings，JOBLENS_STREAM_*）----
	// 单层语义：同一逻辑流的所有分支共享记录/字节配额（原 viz lease + TAP 流预算两层合并为一层）；
	// 超限报 logical_request_budget（error 帧）；准入拒绝报 AdmissionError（HTTP 429）。
	StreamMaxBytes          int64 `env:"JOBLENS_STREAM_MAX_BYTES" envDefault:"134217728"`  // 拉取响应字节上限（legacy max_bytes）
	StreamMaxRecords        int   `env:"JOBLENS_STREAM_MAX_RECORDS" envDefault:"100000"`   // 记录总数上限（legacy StreamQuery.max_records 默认）
	StreamBranchConcurrency int   `env:"JOBLENS_STREAM_BRANCH_CONCURRENCY" envDefault:"3"` // 详情分支并发上限（legacy branch_concurrency，le=8）
	StreamAdmissionTotal    int   `env:"JOBLENS_STREAM_TOTAL" envDefault:"12"`             // 准入：全局并发流
	StreamAdmissionAgent    int   `env:"JOBLENS_STREAM_AGENT" envDefault:"8"`              // 准入：agent 车道并发
	StreamAdmissionSubject  int   `env:"JOBLENS_STREAM_SUBJECT" envDefault:"2"`            // 准入：每 subject 并发
	StreamAdmissionCluster  int   `env:"JOBLENS_STREAM_CLUSTER" envDefault:"10"`           // 准入：每 cluster 名并发

	// ---- 分享 / Agent 令牌 / 对外地址 ----
	ShareTTLHours         int    `env:"JOBLENS_SHARE_TTL_HOURS" envDefault:"168"`
	AgentTokenTTLHours    int    `env:"JOBLENS_AGENT_TOKEN_TTL_HOURS" envDefault:"720"`
	PublicBaseURL         string `env:"JOBLENS_PUBLIC_BASE_URL"` // 为空时 Normalize 回落 FrontendPublicBaseURL
	FrontendPublicBaseURL string `env:"JOBLENS_FRONTEND_PUBLIC_BASE_URL"`

	// ---- Job profile 流（设计稿 v2 的 B 门最小切片）----
	// ProfileAgentURL 是显式指定的节点 Trigger base URL（如 http://192.168.82.26:7592）。
	// 首版切片不走 registry 解析：集群 scheme 只有在管理 API 可用时才存在，
	// 而这条入口必须先能对单个已知节点验证真链路。为空时不猜测地址，直接 503。
	ProfileAgentURL string `env:"JOBLENS_PROFILE_AGENT_URL"`
	// 固定节点试点：只允许该逻辑集群的作业属主发起限时采集，空值关闭。
	ProfileCaptureCluster string `env:"JOBLENS_PROFILE_CAPTURE_CLUSTER"`
	// ProfileTriggerToken 是节点统一鉴权令牌的兜底：集群 scheme 的
	// extra.trigger_token 优先；未配置集群元数据时用本值。空串表示不注入。
	ProfileTriggerToken string `env:"JOBLENS_PROFILE_TRIGGER_TOKEN"`
	// ProfileStreamTotal / ProfileStreamSubject 是 profile 流的并发配额
	// （试点建议：全局 8、单调用方 2；超限回 429，不排队）。
	ProfileStreamTotal   int `env:"JOBLENS_PROFILE_STREAM_TOTAL" envDefault:"8"`
	ProfileStreamSubject int `env:"JOBLENS_PROFILE_STREAM_SUBJECT" envDefault:"2"`
	// ProfileStreamWriteTimeoutSeconds 是每次写/读的滚动进度期限：
	// 客户端停读时用它打断阻塞写，而不是无限占住连接。
	ProfileStreamWriteTimeoutSeconds int `env:"JOBLENS_PROFILE_STREAM_WRITE_TIMEOUT" envDefault:"10"`
	ProfileStreamWriteTimeout        time.Duration

	// ---- TAP 对拍（过渡期专用，Phase 3 后废弃）----
	TapBaseURL string `env:"TAP_BASE_URL" envDefault:"http://192.168.82.46:8080"`
	TapTimeout int    `env:"TAP_TIMEOUT" envDefault:"10"` // 秒
}

// Normalize 填充派生默认值并归一化，语义对齐 legacy/backend/config 的 get_*：
// SQLITE_DB_PATH 覆盖 DB_PATH、秒数换算 Duration、PublicBaseURL 回落、
// PackageDir 取工作目录、backend 非法值降级、URL 去尾斜杠、HiddenClusters 去空项。
func (v *VizConfig) Normalize() {
	// legacy：SQLITE_DB_PATH 设置时覆盖 DB_PATH
	if v.SQLiteDBPath != "" {
		v.DBPath = v.SQLiteDBPath
	}

	// 秒 → Duration（legacy 环境变量单位为纯秒数）
	v.SessionTTL = time.Duration(v.SessionTTLSeconds) * time.Second
	v.OIDCTimeout = time.Duration(v.OIDCTimeoutSeconds) * time.Second
	v.ReadyTimeout = time.Duration(v.ReadyTimeoutSeconds) * time.Second
	v.ReadyCacheTTL = time.Duration(v.ReadyCacheTTLSeconds) * time.Second
	v.ProfileStreamWriteTimeout = time.Duration(v.ProfileStreamWriteTimeoutSeconds) * time.Second
	if v.ProfileStreamWriteTimeout <= 0 {
		v.ProfileStreamWriteTimeout = 10 * time.Second
	}
	if v.ProfileStreamTotal < 1 {
		v.ProfileStreamTotal = 1
	}
	if v.ProfileStreamSubject < 1 {
		v.ProfileStreamSubject = 1
	}
	if v.ReadyTimeout <= 0 {
		v.ReadyTimeout = 3 * time.Second
	}
	if v.ReadyCacheTTL < 0 {
		v.ReadyCacheTTL = 0
	}

	// legacy get_public_base_url：JOBLENS_PUBLIC_BASE_URL 空时回落 JOBLENS_FRONTEND_PUBLIC_BASE_URL
	if v.PublicBaseURL == "" {
		v.PublicBaseURL = v.FrontendPublicBaseURL
	}

	// legacy get_package_dir：未设置时取当前工作目录
	if v.PackageDir == "" {
		if wd, err := os.Getwd(); err == nil {
			v.PackageDir = wd
		}
	}

	// 枚举值归一化（strip + lower，对齐 legacy）
	v.AuthMode = strings.ToLower(strings.TrimSpace(v.AuthMode))
	v.UserGroupsSource = strings.ToLower(strings.TrimSpace(v.UserGroupsSource))
	v.CondorBackend = normalizeSchedulerBackend(v.CondorBackend)
	v.SlurmBackend = normalizeSchedulerBackend(v.SlurmBackend)

	// 字符串字段去首尾空白（对齐 legacy 各 get_* 的 .strip()）
	for _, s := range []*string{
		&v.AuthLaunchURLTmpl,
		&v.AuthExchangeURL,
		&v.UserGroupsURL,
		&v.AuthServiceName,
		&v.AuthServiceSecret,
		&v.AdminPassword,
		&v.UserGroupsCommand,
		&v.ClusterMappingsFile,
		&v.OIDCClientID,
		&v.OIDCClientSecret,
		&v.OIDCRedirectURI,
		&v.OIDCScopes,
		&v.OIDCAdminGroups,
	} {
		*s = strings.TrimSpace(*s)
	}

	// URL 去首尾空白 + 去尾部斜杠（对齐 legacy strip() + rstrip("/")）
	for _, u := range []*string{
		&v.AuthPublicBaseURL,
		&v.FrontendPublicBaseURL,
		&v.PublicBaseURL,
		&v.TapBaseURL,
		&v.CondorRestdBaseURL,
		&v.SlurmRestdBaseURL,
		&v.RegistryServicesURL,
		&v.OIDCIssuer,
		&v.ProfileAgentURL,
	} {
		*u = strings.TrimRight(strings.TrimSpace(*u), "/")
	}

	// legacy get_auth_redirect_param_name：.strip() 后为空回退 "redirect"
	v.AuthRedirectParam = strings.TrimSpace(v.AuthRedirectParam)
	if v.AuthRedirectParam == "" {
		v.AuthRedirectParam = "redirect"
	}

	// legacy get_hidden_clusters：去除每项首尾空白并过滤空项
	if len(v.HiddenClusters) > 0 {
		kept := make([]string, 0, len(v.HiddenClusters))
		for _, c := range v.HiddenClusters {
			if c = strings.TrimSpace(c); c != "" {
				kept = append(kept, c)
			}
		}
		v.HiddenClusters = kept
	}
}

// Validate 校验必须在启动期 fail-fast 的取值约束（对齐 legacy 报错语义）。
func (v *VizConfig) Validate() error {
	// legacy _get_positive_int_env：分享 / Agent 令牌 TTL 为 0 或负数拒绝启动
	if v.ShareTTLHours <= 0 {
		return fmt.Errorf("JOBLENS_SHARE_TTL_HOURS 必须是正整数: %d", v.ShareTTLHours)
	}
	if v.AgentTokenTTLHours <= 0 {
		return fmt.Errorf("JOBLENS_AGENT_TOKEN_TTL_HOURS 必须是正整数: %d", v.AgentTokenTTLHours)
	}
	// legacy StreamSettings（pydantic gt=0/le=8）：预算与准入取值非法时启动即失败
	if v.StreamMaxBytes <= 0 {
		return fmt.Errorf("JOBLENS_STREAM_MAX_BYTES 必须是正整数: %d", v.StreamMaxBytes)
	}
	if v.StreamMaxRecords <= 0 {
		return fmt.Errorf("JOBLENS_STREAM_MAX_RECORDS 必须是正整数: %d", v.StreamMaxRecords)
	}
	if v.StreamBranchConcurrency <= 0 || v.StreamBranchConcurrency > 8 {
		return fmt.Errorf("JOBLENS_STREAM_BRANCH_CONCURRENCY 必须在 1..8: %d", v.StreamBranchConcurrency)
	}
	if v.StreamAdmissionTotal <= 0 {
		return fmt.Errorf("JOBLENS_STREAM_TOTAL 必须是正整数: %d", v.StreamAdmissionTotal)
	}
	if v.StreamAdmissionAgent <= 0 {
		return fmt.Errorf("JOBLENS_STREAM_AGENT 必须是正整数: %d", v.StreamAdmissionAgent)
	}
	if v.StreamAdmissionSubject <= 0 {
		return fmt.Errorf("JOBLENS_STREAM_SUBJECT 必须是正整数: %d", v.StreamAdmissionSubject)
	}
	if v.StreamAdmissionCluster <= 0 {
		return fmt.Errorf("JOBLENS_STREAM_CLUSTER 必须是正整数: %d", v.StreamAdmissionCluster)
	}
	return nil
}

// normalizeSchedulerBackend 归一化调度器后端类型：strip + lower，
// 非法值降级为 command（对齐 legacy get_condor_backend / get_slurm_backend）。
func normalizeSchedulerBackend(backend string) string {
	b := strings.ToLower(strings.TrimSpace(backend))
	if b != "restd" && b != "command" {
		return "command"
	}
	return b
}
