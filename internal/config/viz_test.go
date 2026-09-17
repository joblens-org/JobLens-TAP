package config

import (
	"os"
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

	// 存储默认值
	if v.DBPath != "/var/lib/joblens/joblens.db" {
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
	if v.VisibilityCacheTTL != 30 {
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
