// 启动期认证配置校验，对照 legacy config/__init__.py 的 validate_auth_config
// 与 get_auth_mode 枚举校验（Task 1 接盘项）。
package auth

import (
	"fmt"
	"strings"

	"github.com/joblens/tap/internal/config"
)

// ValidAuthModes 对照 Python VALID_AUTH_MODES（6 取值；external_ticket 与
// legacy_compat 行为等价——Phase 0 契约冻结口径）。
var ValidAuthModes = map[string]struct{}{
	"disabled":        {},
	"dev":             {},
	"external_ticket": {},
	"legacy_compat":   {},
	"oidc":            {},
	"passwd":          {},
}

// ValidateAuthMode 校验模式取值（调用方保证已 Normalize：strip + lower）。
func ValidateAuthMode(mode string) error {
	if _, ok := ValidAuthModes[mode]; !ok {
		return fmt.Errorf("JOBLENS_AUTH_MODE 必须是 disabled、dev、external_ticket、legacy_compat、oidc 或 passwd，当前值 %q", mode)
	}
	return nil
}

// ValidateAuthConfig 对照 Python validate_auth_config：disabled 严禁绑定非
// localhost；dev 放行任意地址；oidc 要求 ISSUER/CLIENT_ID/REDIRECT_URI 与
// COOKIE_SECURE；passwd 要求 COOKIE_SECURE（ADMIN_PASSWORD 缺失仅告警，不拒绝）；
// external_ticket/legacy_compat 要求 SERVICE_SECRET/EXCHANGE_URL/
// LAUNCH_URL_TEMPLATE 与 COOKIE_SECURE。bindHost 为服务绑定地址
// （Python 端读环境变量 HOST，Go 端由调用方传入）。
func ValidateAuthConfig(cfg *config.VizConfig, bindHost string) error {
	if err := ValidateAuthMode(cfg.AuthMode); err != nil {
		return err
	}
	switch cfg.AuthMode {
	case "disabled":
		// disabled 无任何认证且 is_admin=false，严禁暴露到非 localhost
		if bindHost != "127.0.0.1" && bindHost != "localhost" && bindHost != "" {
			return fmt.Errorf(
				"JOBLENS_AUTH_MODE=disabled 禁止绑定到 %s（非 localhost）；disabled 模式无任何认证，生产环境必须使用 external_ticket 模式并配置 SERVICE_SECRET/EXCHANGE_URL", bindHost)
		}
		return nil
	case "dev":
		// dev 以管理员身份放行所有请求：允许绑定任意地址（内网测试环境；
		// Python 端此处打印醒目警告，Go 端由调用方负责记录日志）
		return nil
	case "oidc":
		for field, val := range map[string]string{
			"issuer":       cfg.OIDCIssuer,
			"client_id":    cfg.OIDCClientID,
			"redirect_uri": cfg.OIDCRedirectURI,
		} {
			if val == "" {
				return fmt.Errorf("oidc 模式缺少必填配置: JOBLENS_AUTH_OIDC_%s", strings.ToUpper(field))
			}
		}
		if !cfg.CookieSecure {
			return fmt.Errorf("oidc 模式要求 JOBLENS_AUTH_COOKIE_SECURE=true（session cookie 使用 __Host- 前缀，要求 Secure）")
		}
		return nil
	case "passwd":
		if !cfg.CookieSecure {
			return fmt.Errorf("passwd 模式要求 JOBLENS_AUTH_COOKIE_SECURE=true（session cookie 使用 __Host- 前缀，要求 Secure）")
		}
		return nil
	default:
		// external_ticket / legacy_compat：强制完整配置
		for field, val := range map[string]string{
			"SERVICE_SECRET":      cfg.AuthServiceSecret,
			"EXCHANGE_URL":        cfg.AuthExchangeURL,
			"LAUNCH_URL_TEMPLATE": cfg.AuthLaunchURLTmpl,
		} {
			if val == "" {
				return fmt.Errorf("JOBLENS_AUTH_%s 不能为空（external_ticket/legacy_compat 模式必填）", field)
			}
		}
		if !cfg.CookieSecure {
			return fmt.Errorf("JOBLENS_AUTH_COOKIE_SECURE 必须为 true（session cookie 使用 __Host- 前缀，要求 Secure）")
		}
		return nil
	}
}
