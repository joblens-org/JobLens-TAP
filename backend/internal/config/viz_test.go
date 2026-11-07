package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

// unsetEnvForTest 在测试期间清除指定环境变量（宿主环境可能残留同 名变量，
// 会污染默认值断言），测试结束后恢复原值。
func unsetEnvForTest(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		old, ok := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
		if ok {
			t.Cleanup(func() { os.Setenv(name, old) })
		}
	}
}

// vizEnvNames 是 VizConfig 读取的全部环境变量，默认值测试前统一清空。
var vizEnvNames = []string{
	"JOBLENS_AUTH_MODE", "JOBLENS_AUTH_PUBLIC_BASE_URL", "JOBLENS_AUTH_LAUNCH_URL_TEMPLATE",
	"JOBLENS_AUTH_EXCHANGE_URL", "JOBLENS_AUTH_USER_GROUPS_SOURCE", "JOBLENS_AUTH_USER_GROUPS_URL",
	"JOBLENS_AUTH_USER_GROUPS_COMMAND", "JOBLENS_AUTH_SERVICE_NAME", "JOBLENS_AUTH_SERVICE_SECRET",
	"JOBLENS_AUTH_REDIRECT_PARAM_NAME", "JOBLENS_AUTH_COOKIE_SECURE", "JOBLENS_AUTH_SESSION_TTL_SECONDS",
	"JOBLENS_ADMIN_PASSWORD", "JOBLENS_AUTH_OIDC_ISSUER", "JOBLENS_AUTH_OIDC_CLIENT_ID",
	"JOBLENS_AUTH_OIDC_CLIENT_SECRET", "JOBLENS_AUTH_OIDC_REDIRECT_URI", "JOBLENS_AUTH_OIDC_SCOPES",
	"JOBLENS_AUTH_OIDC_ADMIN_GROUPS", "JOBLENS_AUTH_OIDC_TIMEOUT", "JOBLENS_AUTH_OIDC_TLS_VERIFY",
	"DB_PATH", "SQLITE_DB_PATH", "REGISTRY_HOST", "REGISTRY_PORT", "REGISTRY_SERVICES_URL",
	"JOBLENS_SERVICE_HOST", "JOBLENS_SERVICE_PORT", "CLUSTER_MAPPINGS_FILE", "CLUSTER_MAPPINGS",
	"JOBLENS_HIDDEN_CLUSTERS", "PACKAGE_DIR", "JOBLENS_CONDOR_BACKEND", "HTCONDOR_RESTD_BASE_URL",
	"JOBLENS_SLURM_BACKEND", "SLURM_RESTD_BASE_URL", "SLURM_API_VERSION",
	"JOBLENS_JOB_QUERY_CACHE_TTL", "JOBLENS_VISIBILITY_CACHE_TTL",
	"JOBLENS_SHARE_TTL_HOURS", "JOBLENS_AGENT_TOKEN_TTL_HOURS",
	"JOBLENS_PUBLIC_BASE_URL", "JOBLENS_FRONTEND_PUBLIC_BASE_URL", "TAP_BASE_URL", "TAP_TIMEOUT",
}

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

// TestVizConfigLegacyDefaults 对表 legacy/backend/config/__init__.py：
// 全部相关环境变量未设置时，默认值必须与 legacy get_* 返回值一致。
func TestVizConfigLegacyDefaults(t *testing.T) {
	unsetEnvForTest(t, vizEnvNames...)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	v := cfg.Viz

	// 认证默认值
	if v.AuthMode != "disabled" {
		t.Errorf("AuthMode=%q", v.AuthMode)
	}
	if v.AuthPublicBaseURL != "http://localhost:8000" {
		t.Errorf("AuthPublicBaseURL=%q", v.AuthPublicBaseURL)
	}
	if v.UserGroupsSource != "http" {
		t.Errorf("UserGroupsSource=%q", v.UserGroupsSource)
	}
	if v.UserGroupsCommand != "id -Gn -- {username}" {
		t.Errorf("UserGroupsCommand=%q", v.UserGroupsCommand)
	}
	if v.AuthServiceName != "joblens" || v.AuthRedirectParam != "redirect" {
		t.Errorf("AuthServiceName=%q AuthRedirectParam=%q", v.AuthServiceName, v.AuthRedirectParam)
	}
	if !v.CookieSecure {
		t.Error("CookieSecure default should be true")
	}
	if v.SessionTTL != 28800*time.Second {
		t.Errorf("SessionTTL=%v", v.SessionTTL)
	}
	if v.AdminPassword != "" {
		t.Errorf("AdminPassword=%q", v.AdminPassword)
	}

	// OIDC 默认值（public client：issuer/client_id/redirect_uri 默认空）
	if v.OIDCIssuer != "" || v.OIDCClientID != "" || v.OIDCRedirectURI != "" {
		t.Errorf("oidc endpoints should default empty: %+v", v)
	}
	if v.OIDCScopes != "openid profile" {
		t.Errorf("OIDCScopes=%q", v.OIDCScopes)
	}
	if v.OIDCAdminGroups != "[]" {
		t.Errorf("OIDCAdminGroups=%q", v.OIDCAdminGroups)
	}
	if v.OIDCTimeout != 10*time.Second {
		t.Errorf("OIDCTimeout=%v", v.OIDCTimeout)
	}
	if !v.OIDCTLSVerify {
		t.Error("OIDCTLSVerify default should be true")
	}

	// 存储默认值（对齐 legacy get_db_path；灰度期 Python 单写/Go 只读须打开同一文件）
	if v.DBPath != "/var/lib/fastink/joblens.db" {
		t.Errorf("DBPath=%q", v.DBPath)
	}

	// 服务发现默认值
	if v.RegistryHost != "http://192.168.82.47" || v.RegistryPort != "8080" {
		t.Errorf("RegistryHost=%q RegistryPort=%q", v.RegistryHost, v.RegistryPort)
	}
	if v.RegistryServicesURL != "" {
		t.Errorf("RegistryServicesURL=%q", v.RegistryServicesURL)
	}
	if v.JoblensSvcHost != "http://192.168.82.47" || v.JoblensSvcPort != "8000" {
		t.Errorf("JoblensSvcHost=%q JoblensSvcPort=%q", v.JoblensSvcHost, v.JoblensSvcPort)
	}

	// 集群映射默认值
	if v.ClusterMappingsFile != "" || v.ClusterMappings != "{}" {
		t.Errorf("ClusterMappingsFile=%q ClusterMappings=%q", v.ClusterMappingsFile, v.ClusterMappings)
	}
	if len(v.HiddenClusters) != 0 {
		t.Errorf("HiddenClusters=%v", v.HiddenClusters)
	}

	// PackageDir 默认取当前工作目录（对齐 legacy os.getcwd()）
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if v.PackageDir != wd {
		t.Errorf("PackageDir=%q want %q", v.PackageDir, wd)
	}

	// 调度器后端默认值
	if v.CondorBackend != "restd" || v.SlurmBackend != "restd" {
		t.Errorf("CondorBackend=%q SlurmBackend=%q", v.CondorBackend, v.SlurmBackend)
	}
	if v.CondorRestdBaseURL != "http://htcondor-restd:9680" {
		t.Errorf("CondorRestdBaseURL=%q", v.CondorRestdBaseURL)
	}
	if v.SlurmRestdBaseURL != "http://slurm-restd:8080" {
		t.Errorf("SlurmRestdBaseURL=%q", v.SlurmRestdBaseURL)
	}
	if v.SlurmAPIVersion != "v0.0.44" {
		t.Errorf("SlurmAPIVersion=%q", v.SlurmAPIVersion)
	}

	// 缓存 TTL 默认值（秒）
	if v.JobQueryCacheTTL != 20 {
		t.Errorf("JobQueryCacheTTL=%d", v.JobQueryCacheTTL)
	}
	if v.VisibilityCacheTTL != 90 {
		t.Errorf("VisibilityCacheTTL=%d", v.VisibilityCacheTTL)
	}

	// 分享 / Agent 令牌 / 对外地址默认值
	if v.ShareTTLHours != 168 || v.AgentTokenTTLHours != 720 {
		t.Errorf("ShareTTLHours=%d AgentTokenTTLHours=%d", v.ShareTTLHours, v.AgentTokenTTLHours)
	}
	if v.PublicBaseURL != "" || v.FrontendPublicBaseURL != "" {
		t.Errorf("PublicBaseURL=%q FrontendPublicBaseURL=%q", v.PublicBaseURL, v.FrontendPublicBaseURL)
	}

	// TAP 对拍默认值
	if v.TapBaseURL != "http://192.168.82.46:8080" {
		t.Errorf("TapBaseURL=%q", v.TapBaseURL)
	}
	if v.TapTimeout != 10 {
		t.Errorf("TapTimeout=%d", v.TapTimeout)
	}
}

// TestVizConfigSQLiteOverride 对齐 legacy：SQLITE_DB_PATH 设置时覆盖 DB_PATH。
func TestVizConfigSQLiteOverride(t *testing.T) {
	t.Setenv("DB_PATH", "/tmp/primary.db")
	t.Setenv("SQLITE_DB_PATH", "/tmp/override.db")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.DBPath != "/tmp/override.db" {
		t.Fatalf("DBPath=%q want /tmp/override.db", cfg.Viz.DBPath)
	}

	// 未设置 SQLITE_DB_PATH 时保持 DB_PATH
	t.Setenv("SQLITE_DB_PATH", "")
	t.Setenv("DB_PATH", "/tmp/primary.db")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.DBPath != "/tmp/primary.db" {
		t.Fatalf("DBPath=%q want /tmp/primary.db", cfg.Viz.DBPath)
	}
}

// TestVizConfigPublicBaseURLFallback 对齐 legacy get_public_base_url：
// JOBLENS_PUBLIC_BASE_URL 为空时回落 JOBLENS_FRONTEND_PUBLIC_BASE_URL。
func TestVizConfigPublicBaseURLFallback(t *testing.T) {
	unsetEnvForTest(t, "JOBLENS_PUBLIC_BASE_URL")
	t.Setenv("JOBLENS_FRONTEND_PUBLIC_BASE_URL", "http://fe:3000/")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.FrontendPublicBaseURL != "http://fe:3000" {
		t.Fatalf("FrontendPublicBaseURL=%q", cfg.Viz.FrontendPublicBaseURL)
	}
	if cfg.Viz.PublicBaseURL != "http://fe:3000" {
		t.Fatalf("PublicBaseURL should fall back to frontend url, got %q", cfg.Viz.PublicBaseURL)
	}

	// 显式设置时优先于回落值
	t.Setenv("JOBLENS_PUBLIC_BASE_URL", "http://pub:9000")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.PublicBaseURL != "http://pub:9000" {
		t.Fatalf("PublicBaseURL=%q want http://pub:9000", cfg.Viz.PublicBaseURL)
	}
}

// TestVizConfigSchedulerBackendFallback 对齐 legacy：backend 非法值降级为
// command，合法值大小写不敏感归一化。
func TestVizConfigSchedulerBackendFallback(t *testing.T) {
	t.Setenv("JOBLENS_CONDOR_BACKEND", "bogus")
	t.Setenv("JOBLENS_SLURM_BACKEND", "RESTD")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.CondorBackend != "command" {
		t.Fatalf("CondorBackend=%q want command (fallback)", cfg.Viz.CondorBackend)
	}
	if cfg.Viz.SlurmBackend != "restd" {
		t.Fatalf("SlurmBackend=%q want restd (case-normalized)", cfg.Viz.SlurmBackend)
	}
}

// TestVizConfigURLTrailingSlash 对齐 legacy rstrip("/")：URL 类配置去除尾部斜杠。
func TestVizConfigURLTrailingSlash(t *testing.T) {
	t.Setenv("JOBLENS_AUTH_PUBLIC_BASE_URL", "http://auth:8000//")
	t.Setenv("TAP_BASE_URL", "http://tap:8080/")
	t.Setenv("HTCONDOR_RESTD_BASE_URL", "http://condor:9680/")
	t.Setenv("SLURM_RESTD_BASE_URL", "http://slurm:8080/")
	t.Setenv("JOBLENS_AUTH_OIDC_ISSUER", "https://idp.example.com/")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.AuthPublicBaseURL != "http://auth:8000" {
		t.Errorf("AuthPublicBaseURL=%q", cfg.Viz.AuthPublicBaseURL)
	}
	if cfg.Viz.TapBaseURL != "http://tap:8080" {
		t.Errorf("TapBaseURL=%q", cfg.Viz.TapBaseURL)
	}
	if cfg.Viz.CondorRestdBaseURL != "http://condor:9680" {
		t.Errorf("CondorRestdBaseURL=%q", cfg.Viz.CondorRestdBaseURL)
	}
	if cfg.Viz.SlurmRestdBaseURL != "http://slurm:8080" {
		t.Errorf("SlurmRestdBaseURL=%q", cfg.Viz.SlurmRestdBaseURL)
	}
	if cfg.Viz.OIDCIssuer != "https://idp.example.com" {
		t.Errorf("OIDCIssuer=%q", cfg.Viz.OIDCIssuer)
	}
}

// TestVizConfigHiddenClusters 对齐 legacy get_hidden_clusters：
// 逗号分隔、去除每项首尾空白、过滤空项。
func TestVizConfigHiddenClusters(t *testing.T) {
	t.Setenv("JOBLENS_HIDDEN_CLUSTERS", " test-cluster , ,prod,")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"test-cluster", "prod"}
	if len(cfg.Viz.HiddenClusters) != len(want) {
		t.Fatalf("HiddenClusters=%v want %v", cfg.Viz.HiddenClusters, want)
	}
	for i, c := range want {
		if cfg.Viz.HiddenClusters[i] != c {
			t.Fatalf("HiddenClusters=%v want %v", cfg.Viz.HiddenClusters, want)
		}
	}
}

// TestVizConfigMissingLegacyFields 覆盖对表补齐的缺项（brief 模板遗漏的环境变量）。
func TestVizConfigMissingLegacyFields(t *testing.T) {
	t.Setenv("PACKAGE_DIR", "/opt/joblens")
	t.Setenv("JOBLENS_JOB_QUERY_CACHE_TTL", "60")
	t.Setenv("JOBLENS_VISIBILITY_CACHE_TTL", "0") // <=0 表示禁用缓存
	t.Setenv("REGISTRY_SERVICES_URL", "http://gw.example.com/registry/services/")
	t.Setenv("JOBLENS_FRONTEND_PUBLIC_BASE_URL", "http://fe:3000")
	t.Setenv("JOBLENS_HIDDEN_CLUSTERS", "alpha,beta")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	v := cfg.Viz
	if v.PackageDir != "/opt/joblens" {
		t.Errorf("PackageDir=%q", v.PackageDir)
	}
	if v.JobQueryCacheTTL != 60 {
		t.Errorf("JobQueryCacheTTL=%d", v.JobQueryCacheTTL)
	}
	if v.VisibilityCacheTTL != 0 {
		t.Errorf("VisibilityCacheTTL=%d", v.VisibilityCacheTTL)
	}
	if v.RegistryServicesURL != "http://gw.example.com/registry/services" {
		t.Errorf("RegistryServicesURL=%q", v.RegistryServicesURL)
	}
	if v.FrontendPublicBaseURL != "http://fe:3000" {
		t.Errorf("FrontendPublicBaseURL=%q", v.FrontendPublicBaseURL)
	}
	if len(v.HiddenClusters) != 2 || v.HiddenClusters[0] != "alpha" || v.HiddenClusters[1] != "beta" {
		t.Errorf("HiddenClusters=%v", v.HiddenClusters)
	}
}

// TestVizConfigPositiveIntValidation 对齐 legacy _get_positive_int_env：
// 分享 / Agent 令牌 TTL 为 0 或负数时 Load 必须报错（fail-fast）。
func TestVizConfigPositiveIntValidation(t *testing.T) {
	t.Setenv("JOBLENS_SHARE_TTL_HOURS", "0")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "JOBLENS_SHARE_TTL_HOURS") {
		t.Fatalf("want error mentioning JOBLENS_SHARE_TTL_HOURS, got %v", err)
	}

	t.Setenv("JOBLENS_SHARE_TTL_HOURS", "168")
	t.Setenv("JOBLENS_AGENT_TOKEN_TTL_HOURS", "-1")
	_, err = Load()
	if err == nil || !strings.Contains(err.Error(), "JOBLENS_AGENT_TOKEN_TTL_HOURS") {
		t.Fatalf("want error mentioning JOBLENS_AGENT_TOKEN_TTL_HOURS, got %v", err)
	}

	// 合法正值正常加载
	t.Setenv("JOBLENS_AGENT_TOKEN_TTL_HOURS", "1")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.ShareTTLHours != 168 || cfg.Viz.AgentTokenTTLHours != 1 {
		t.Fatalf("ShareTTLHours=%d AgentTokenTTLHours=%d", cfg.Viz.ShareTTLHours, cfg.Viz.AgentTokenTTLHours)
	}
}

// TestVizConfigStripSemantics 对齐 legacy 各 get_* 的 .strip()：
// 字符串字段去除首尾空白；OIDCIssuer 再去尾斜杠；AuthRedirectParam
// 去空白后为空时回退 "redirect"（对齐 .strip() or "redirect"）。
func TestVizConfigStripSemantics(t *testing.T) {
	t.Setenv("JOBLENS_AUTH_LAUNCH_URL_TEMPLATE", " https://portal/launch ")
	t.Setenv("JOBLENS_AUTH_EXCHANGE_URL", " https://portal/exchange ")
	t.Setenv("JOBLENS_AUTH_USER_GROUPS_URL", " http://groups/api ")
	t.Setenv("JOBLENS_AUTH_SERVICE_NAME", " joblens-svc ")
	t.Setenv("JOBLENS_AUTH_SERVICE_SECRET", " s3cret ")
	t.Setenv("JOBLENS_ADMIN_PASSWORD", " pw123 ")
	t.Setenv("JOBLENS_AUTH_USER_GROUPS_COMMAND", " id -Gn ")
	t.Setenv("CLUSTER_MAPPINGS_FILE", " /etc/mappings.yaml ")
	t.Setenv("JOBLENS_AUTH_OIDC_ISSUER", " https://idp.example.com/ ")
	t.Setenv("JOBLENS_AUTH_OIDC_CLIENT_ID", " client-a ")
	t.Setenv("JOBLENS_AUTH_OIDC_CLIENT_SECRET", " secret-a ")
	t.Setenv("JOBLENS_AUTH_OIDC_REDIRECT_URI", " https://app/cb ")
	t.Setenv("JOBLENS_AUTH_OIDC_SCOPES", " openid email ")
	t.Setenv("JOBLENS_AUTH_OIDC_ADMIN_GROUPS", ` ["ops"] `)
	t.Setenv("JOBLENS_AUTH_REDIRECT_PARAM_NAME", " next ")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	v := cfg.Viz
	if v.AuthLaunchURLTmpl != "https://portal/launch" || v.AuthExchangeURL != "https://portal/exchange" {
		t.Errorf("launch/exchange not stripped: %q %q", v.AuthLaunchURLTmpl, v.AuthExchangeURL)
	}
	if v.UserGroupsURL != "http://groups/api" {
		t.Errorf("UserGroupsURL=%q", v.UserGroupsURL)
	}
	if v.AuthServiceName != "joblens-svc" || v.AuthServiceSecret != "s3cret" || v.AdminPassword != "pw123" {
		t.Errorf("auth strings not stripped: %q %q %q", v.AuthServiceName, v.AuthServiceSecret, v.AdminPassword)
	}
	if v.UserGroupsCommand != "id -Gn" {
		t.Errorf("UserGroupsCommand=%q", v.UserGroupsCommand)
	}
	if v.ClusterMappingsFile != "/etc/mappings.yaml" {
		t.Errorf("ClusterMappingsFile=%q", v.ClusterMappingsFile)
	}
	if v.OIDCIssuer != "https://idp.example.com" { // strip + 去尾斜杠
		t.Errorf("OIDCIssuer=%q", v.OIDCIssuer)
	}
	if v.OIDCClientID != "client-a" || v.OIDCClientSecret != "secret-a" || v.OIDCRedirectURI != "https://app/cb" {
		t.Errorf("oidc strings not stripped: %q %q %q", v.OIDCClientID, v.OIDCClientSecret, v.OIDCRedirectURI)
	}
	if v.OIDCScopes != "openid email" {
		t.Errorf("OIDCScopes=%q", v.OIDCScopes)
	}
	if v.OIDCAdminGroups != `["ops"]` {
		t.Errorf("OIDCAdminGroups=%q", v.OIDCAdminGroups)
	}
	if v.AuthRedirectParam != "next" {
		t.Errorf("AuthRedirectParam=%q", v.AuthRedirectParam)
	}

	// 全空白回退默认 "redirect"
	t.Setenv("JOBLENS_AUTH_REDIRECT_PARAM_NAME", "   ")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.AuthRedirectParam != "redirect" {
		t.Errorf("AuthRedirectParam=%q want redirect", cfg.Viz.AuthRedirectParam)
	}
}

// TestVizConfigLegacyBoolVocabulary 对齐 legacy 词表 {"1","true","yes"}：
// yes/YES 视为 true，no/0/false 及任意非法词表值视为 false，不报错。
func TestVizConfigLegacyBoolVocabulary(t *testing.T) {
	t.Setenv("JOBLENS_AUTH_COOKIE_SECURE", "yes")
	t.Setenv("JOBLENS_AUTH_OIDC_TLS_VERIFY", "YES")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Viz.CookieSecure {
		t.Error("COOKIE_SECURE=yes should be true")
	}
	if !cfg.Viz.OIDCTLSVerify {
		t.Error("OIDC_TLS_VERIFY=YES should be true")
	}

	t.Setenv("JOBLENS_AUTH_COOKIE_SECURE", "no")
	t.Setenv("JOBLENS_AUTH_OIDC_TLS_VERIFY", "0")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Viz.CookieSecure {
		t.Error("COOKIE_SECURE=no should be false")
	}
	if cfg.Viz.OIDCTLSVerify {
		t.Error("OIDC_TLS_VERIFY=0 should be false")
	}
}

// TestVizConfigEmptyEnvFallsBackToDefault 锁定 caarlos0/env v11 行为：
// 环境变量存在但为空字符串时回退 envDefault（v11.4.0 getOr 显式支持），
// 不报错，对齐 legacy 对空值"视同未设置"的容错预期。
func TestVizConfigEmptyEnvFallsBackToDefault(t *testing.T) {
	t.Setenv("JOBLENS_SHARE_TTL_HOURS", "")
	t.Setenv("JOBLENS_AUTH_SESSION_TTL_SECONDS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("empty env should fall back to defaults, got err: %v", err)
	}
	if cfg.Viz.ShareTTLHours != 168 {
		t.Errorf("ShareTTLHours=%d want 168", cfg.Viz.ShareTTLHours)
	}
	if cfg.Viz.SessionTTL != 28800*time.Second {
		t.Errorf("SessionTTL=%v want 28800s", cfg.Viz.SessionTTL)
	}
}

// TestVizConfigStreamBudgetDefaultsAndOverrides 对齐 legacy StreamSettings 默认值：
// max_bytes=128MiB、max_records=100000、branch_concurrency=3、准入 12/8/2/10。
func TestVizConfigStreamBudgetDefaultsAndOverrides(t *testing.T) {
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	v := cfg.Viz
	if v.StreamMaxBytes != 134217728 || v.StreamMaxRecords != 100000 || v.StreamBranchConcurrency != 3 {
		t.Errorf("stream defaults: bytes=%d records=%d concurrency=%d", v.StreamMaxBytes, v.StreamMaxRecords, v.StreamBranchConcurrency)
	}
	if v.StreamAdmissionTotal != 12 || v.StreamAdmissionAgent != 8 || v.StreamAdmissionSubject != 2 || v.StreamAdmissionCluster != 10 {
		t.Errorf("admission defaults: %d/%d/%d/%d", v.StreamAdmissionTotal, v.StreamAdmissionAgent, v.StreamAdmissionSubject, v.StreamAdmissionCluster)
	}

	t.Setenv("JOBLENS_STREAM_MAX_BYTES", "1024")
	t.Setenv("JOBLENS_STREAM_MAX_RECORDS", "50")
	t.Setenv("JOBLENS_STREAM_BRANCH_CONCURRENCY", "5")
	t.Setenv("JOBLENS_STREAM_TOTAL", "4")
	t.Setenv("JOBLENS_STREAM_AGENT", "3")
	t.Setenv("JOBLENS_STREAM_SUBJECT", "1")
	t.Setenv("JOBLENS_STREAM_CLUSTER", "2")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	v = cfg.Viz
	if v.StreamMaxBytes != 1024 || v.StreamMaxRecords != 50 || v.StreamBranchConcurrency != 5 {
		t.Errorf("stream overrides: bytes=%d records=%d concurrency=%d", v.StreamMaxBytes, v.StreamMaxRecords, v.StreamBranchConcurrency)
	}
	if v.StreamAdmissionTotal != 4 || v.StreamAdmissionAgent != 3 || v.StreamAdmissionSubject != 1 || v.StreamAdmissionCluster != 2 {
		t.Errorf("admission overrides: %d/%d/%d/%d", v.StreamAdmissionTotal, v.StreamAdmissionAgent, v.StreamAdmissionSubject, v.StreamAdmissionCluster)
	}
}

func TestVizConfigStreamBudgetValidation(t *testing.T) {
	t.Setenv("JOBLENS_STREAM_MAX_RECORDS", "0")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "JOBLENS_STREAM_MAX_RECORDS") {
		t.Fatalf("want JOBLENS_STREAM_MAX_RECORDS error, got %v", err)
	}

	t.Setenv("JOBLENS_STREAM_MAX_RECORDS", "100000")
	t.Setenv("JOBLENS_STREAM_BRANCH_CONCURRENCY", "9")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "JOBLENS_STREAM_BRANCH_CONCURRENCY") {
		t.Fatalf("want JOBLENS_STREAM_BRANCH_CONCURRENCY error (le=8), got %v", err)
	}

	t.Setenv("JOBLENS_STREAM_BRANCH_CONCURRENCY", "3")
	t.Setenv("JOBLENS_STREAM_MAX_BYTES", "-1")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "JOBLENS_STREAM_MAX_BYTES") {
		t.Fatalf("want JOBLENS_STREAM_MAX_BYTES error, got %v", err)
	}
}
