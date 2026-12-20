package share

import (
	"encoding/json"
	"time"

	"github.com/joblens/tap/internal/store"
)

// AgentPathPrefix 访问令牌面对外路径前缀（数据消费经 /api/v2/agent/{token}/jobs/...）。
const AgentPathPrefix = "/api/v2/agent/"

// utcNowISO 返回当前 UTC 时间串，与 store 层写入的 ISO8601（+00:00 后缀）同族，
// 保证字典序比较即时间序（对齐 legacy share.service._utc_now_iso）。
func utcNowISO() string {
	return time.Now().UTC().Truncate(time.Microsecond).
		Format("2006-01-02T15:04:05.999999-07:00")
}

// TokenValid 判定 token 记录是否有效：未撤销且未过期（存在性由调用方判定）。
//
// 对齐 legacy share.service.is_token_valid：时间比较沿用 DB 写入的 UTC ISO8601
// 字符串（同格式可字典序比较）。
func TokenValid(revoked bool, expiresAt string) bool {
	if revoked {
		return false
	}
	if expiresAt == "" {
		return false
	}
	return expiresAt > utcNowISO()
}

// AgentTokenValid 判定 Agent token 记录是否有效（nil 视为无效）。
func AgentTokenValid(t *store.AgentToken) bool {
	if t == nil {
		return false
	}
	return TokenValid(t.Revoked, t.ExpiresAt)
}

// ParseUserGroups 从 token 记录反序列化 user_groups（canonical JSON 数组）。
//
// 对齐 legacy api/relay.py 的 _parse_user_groups：非 JSON 数组/非字符串数组时
// 返回空切片（不报错，调用方继续以空授权处理）。
func ParseUserGroups(raw string) []string {
	if raw == "" {
		return []string{}
	}
	var parsed []any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return []string{}
	}
	groups := make([]string, 0, len(parsed))
	for _, item := range parsed {
		text, ok := item.(string)
		if !ok {
			return []string{}
		}
		groups = append(groups, text)
	}
	return groups
}

// BuildPublicURL 把对外路径拼到公网 base URL 之后（对齐 build_public_url 的
// `configured + path` 分支；无配置时的转发头恢复由 vizapi 层负责）。
func BuildPublicURL(publicBase, path string) string {
	return publicBase + path
}

// BuildIntroURL 返回字段释义文档的对外绝对 URL（访问令牌面，须带令牌访问）。
func BuildIntroURL(publicBase, token string) string {
	return BuildPublicURL(publicBase, AgentPathPrefix+token+"/data-intro")
}

// AgentTokenView 是 agent_tokens 行的对外投影（对齐 Python dict(row) 的列名）。
// revoked 输出 0/1；last_used_at 为空时输出 JSON null。
type AgentTokenView struct {
	Username   string `json:"username"`
	Token      string `json:"token"`
	UserGroups string `json:"user_groups"`
	IsAdmin    int64  `json:"is_admin"`
	CreatedAt  string `json:"created_at"`
	ExpiresAt  string `json:"expires_at"`
	Revoked    int64  `json:"revoked"`
	LastUsedAt any    `json:"last_used_at"`
}

// AgentTokenViewFrom 把 store.AgentToken 映射为对外投影；nil → nil（data 为 null）。
func AgentTokenViewFrom(t *store.AgentToken) any {
	if t == nil {
		return nil
	}
	view := AgentTokenView{
		Username: t.Username, Token: t.Token, UserGroups: t.UserGroups,
		CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt,
	}
	if t.IsAdmin {
		view.IsAdmin = 1
	}
	if t.Revoked {
		view.Revoked = 1
	}
	if t.LastUsedAt.Valid {
		view.LastUsedAt = t.LastUsedAt.String
	}
	return view
}
