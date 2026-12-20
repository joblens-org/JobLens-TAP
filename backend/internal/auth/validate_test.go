package auth

// validate_auth_config 测试：模式矩阵对照 legacy config/__init__.py 的
// validate_auth_config + get_auth_mode 枚举校验（Task 1 接盘项）。

import (
	"strings"
	"testing"

	"github.com/joblens/tap/internal/config"
)

// baseCfg 返回全量合法配置（oidc/passwd/external_ticket 均可通过），
// 各用例按需破坏单项。
func baseCfg() *config.VizConfig {
	return &config.VizConfig{
		AuthMode:          "oidc",
		OIDCIssuer:        "https://sso.example.com",
		OIDCClientID:      "joblens",
		OIDCRedirectURI:   "https://joblens.example.com/auth/oidc/callback",
		CookieSecure:      true,
		AdminPassword:     "secret-pass",
		AuthServiceSecret: "svc-secret",
		AuthExchangeURL:   "https://fastink.example.com/exchange",
		AuthLaunchURLTmpl: "https://fastink.example.com/launch/{service_name}",
	}
}

func TestValidateAuthMode(t *testing.T) {
	for _, mode := range []string{"disabled", "dev", "external_ticket", "legacy_compat", "oidc", "passwd"} {
		if err := ValidateAuthMode(mode); err != nil {
			t.Errorf("valid mode %q rejected: %v", mode, err)
		}
	}
	for _, mode := range []string{"", "Enabled", "passwd ", "sso", "null"} {
		if err := ValidateAuthMode(mode); err == nil {
			t.Errorf("invalid mode %q accepted", mode)
		}
	}
}

func TestValidateAuthConfigDisabledHostBinding(t *testing.T) {
	cfg := baseCfg()
	cfg.AuthMode = "disabled"
	// 非 localhost 绑定 → 拒绝（无认证裸奔防护）
	for _, host := range []string{"0.0.0.0", "192.168.1.10", "example.com"} {
		if err := ValidateAuthConfig(cfg, host); err == nil {
			t.Errorf("disabled mode bound to %q accepted", host)
		} else if !strings.Contains(err.Error(), "disabled") {
			t.Errorf("error should name disabled mode: %v", err)
		}
	}
	// localhost 家族放行
	for _, host := range []string{"127.0.0.1", "localhost", ""} {
		if err := ValidateAuthConfig(cfg, host); err != nil {
			t.Errorf("disabled mode bound to %q rejected: %v", host, err)
		}
	}
}

func TestValidateAuthConfigDevAllowsAnyHost(t *testing.T) {
	cfg := baseCfg()
	cfg.AuthMode = "dev"
	for _, host := range []string{"", "127.0.0.1", "0.0.0.0", "10.0.0.1"} {
		if err := ValidateAuthConfig(cfg, host); err != nil {
			t.Errorf("dev mode bound to %q rejected: %v", host, err)
		}
	}
}

func TestValidateAuthConfigOIDC(t *testing.T) {
	// 缺各必填项逐一报错且指明字段
	for _, field := range []struct {
		name   string // 报错中出现的 env 片段（大写，对照 Python k.upper()）
		probe  string // 小写字段名（断言兼容）
		mutate func(*config.VizConfig)
	}{
		{"ISSUER", "issuer", func(c *config.VizConfig) { c.OIDCIssuer = "" }},
		{"CLIENT_ID", "client_id", func(c *config.VizConfig) { c.OIDCClientID = "" }},
		{"REDIRECT_URI", "redirect_uri", func(c *config.VizConfig) { c.OIDCRedirectURI = "" }},
	} {
		cfg := baseCfg()
		cfg.AuthMode = "oidc"
		field.mutate(cfg)
		err := ValidateAuthConfig(cfg, "0.0.0.0")
		if err == nil {
			t.Errorf("oidc mode missing %s accepted", field.probe)
		} else if !strings.Contains(err.Error(), field.name) {
			t.Errorf("error should name missing field %s: %v", field.probe, err)
		}
	}
	// cookie 不 secure → 拒绝（__Host- 前缀要求）
	cfg := baseCfg()
	cfg.AuthMode = "oidc"
	cfg.CookieSecure = false
	if err := ValidateAuthConfig(cfg, "0.0.0.0"); err == nil {
		t.Fatal("oidc mode with insecure cookie accepted")
	}
	// 全量合法 → 通过（任意绑定）
	cfg2 := baseCfg()
	if err := ValidateAuthConfig(cfg2, "0.0.0.0"); err != nil {
		t.Fatalf("valid oidc config rejected: %v", err)
	}
}

func TestValidateAuthConfigPasswd(t *testing.T) {
	cfg := baseCfg()
	cfg.AuthMode = "passwd"
	cfg.CookieSecure = false
	if err := ValidateAuthConfig(cfg, "0.0.0.0"); err == nil {
		t.Fatal("passwd mode with insecure cookie accepted")
	}
	// secure + 无 admin 密码 → 通过（Python 仅告警，不拒绝）
	cfg.CookieSecure = true
	cfg.AdminPassword = ""
	if err := ValidateAuthConfig(cfg, "0.0.0.0"); err != nil {
		t.Fatalf("passwd mode without admin password rejected: %v", err)
	}
}

// external_ticket 与 legacy_compat 行为等价（Phase 0 契约冻结口径）。
func TestValidateAuthConfigExternalTicketModes(t *testing.T) {
	for _, mode := range []string{"external_ticket", "legacy_compat"} {
		// 全量合法
		cfg := baseCfg()
		cfg.AuthMode = mode
		if err := ValidateAuthConfig(cfg, "0.0.0.0"); err != nil {
			t.Fatalf("%s valid config rejected: %v", mode, err)
		}
		// 逐项缺失必填
		for _, field := range []struct {
			name   string
			mutate func(*config.VizConfig)
		}{
			{"SERVICE_SECRET", func(c *config.VizConfig) { c.AuthServiceSecret = "" }},
			{"EXCHANGE_URL", func(c *config.VizConfig) { c.AuthExchangeURL = "" }},
			{"LAUNCH_URL_TEMPLATE", func(c *config.VizConfig) { c.AuthLaunchURLTmpl = "" }},
		} {
			cfg := baseCfg()
			cfg.AuthMode = mode
			field.mutate(cfg)
			err := ValidateAuthConfig(cfg, "0.0.0.0")
			if err == nil {
				t.Errorf("%s missing %s accepted", mode, field.name)
			} else if !strings.Contains(err.Error(), field.name) {
				t.Errorf("%s: error should name %s: %v", mode, field.name, err)
			}
		}
		// cookie 不 secure → 拒绝
		cfg = baseCfg()
		cfg.AuthMode = mode
		cfg.CookieSecure = false
		if err := ValidateAuthConfig(cfg, "0.0.0.0"); err == nil {
			t.Errorf("%s with insecure cookie accepted", mode)
		}
	}
}

func TestValidateAuthConfigRejectsInvalidMode(t *testing.T) {
	cfg := baseCfg()
	cfg.AuthMode = "anonymous"
	if err := ValidateAuthConfig(cfg, "127.0.0.1"); err == nil {
		t.Fatal("invalid auth mode accepted by ValidateAuthConfig")
	}
}
