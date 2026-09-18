package share

import (
	"context"
	"encoding/json"
	"time"

	"github.com/joblens/tap/internal/detail"
	"github.com/joblens/tap/internal/store"
)

// Job 数据中转端点的对外路径前缀（对齐 legacy share.service.SHARE_PATH_PREFIX）。
const SharePathPrefix = "/api/v2/share/"

// 公开静态介绍文档路径（对齐 legacy share.service.INTRO_PATH）。
const IntroPath = "/api/v2/docs/data-intro"

// wsProtocolVersion 对外协议版本，单一来源为 Phase 2 的 detail.ProtocolVersion。
const wsProtocolVersion = detail.ProtocolVersion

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

// ShareTokenValid 判定分享 token 记录是否有效（nil 视为无效）。
func ShareTokenValid(t *store.ShareToken) bool {
	if t == nil {
		return false
	}
	return TokenValid(t.Revoked, t.ExpiresAt)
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

// BuildShareURL 返回 Job 数据分享链接的对外绝对 URL。
func BuildShareURL(publicBase, token string) string {
	return BuildPublicURL(publicBase, SharePathPrefix+token)
}

// BuildIntroURL 返回公开介绍文档的对外绝对 URL。
func BuildIntroURL(publicBase string) string {
	return BuildPublicURL(publicBase, IntroPath)
}

// ShareTokenView 是 share_tokens 行的对外投影（对齐 Python dict(row) 的列名）。
// revoked 输出 0/1（Python sqlite3 INTEGER 原样序列化，非 bool）。
type ShareTokenView struct {
	ID             int64  `json:"id"`
	Token          string `json:"token"`
	ClusterName    string `json:"cluster_name"`
	JobID          string `json:"job_id"`
	UserGroups     string `json:"user_groups"`
	CreatedBy      string `json:"created_by"`
	CreatedAt      string `json:"created_at"`
	ExpiresAt      string `json:"expires_at"`
	Revoked        int64  `json:"revoked"`
	AccessCount    int64  `json:"access_count"`
	LastAccessedAt any    `json:"last_accessed_at"`
}

// ShareTokenViewFrom 把 store.ShareToken 映射为对外投影。
func ShareTokenViewFrom(t *store.ShareToken) ShareTokenView {
	view := ShareTokenView{
		ID: t.ID, Token: t.Token, ClusterName: t.ClusterName, JobID: t.JobID,
		UserGroups: t.UserGroups, CreatedBy: t.CreatedBy, CreatedAt: t.CreatedAt,
		ExpiresAt: t.ExpiresAt, AccessCount: t.AccessCount,
	}
	if t.Revoked {
		view.Revoked = 1
	}
	if t.LastAccessedAt.Valid {
		view.LastAccessedAt = t.LastAccessedAt.String
	}
	return view
}

// ShareLink 是幂等创建分享的返回：share_tokens 行投影 + 4 个派生 URL/版本字段
// （对齐 legacy create_job_share 在 dict(row) 上追加 url/stream_url/
// protocol_version/availability_url）。
type ShareLink struct {
	ShareTokenView
	URL             string `json:"url"`
	StreamURL       string `json:"stream_url"`
	AvailabilityURL string `json:"availability_url"`
	ProtocolVersion int    `json:"protocol_version"`
}

// CreateShareParams 是 CreateJobShare 的输入。
type CreateShareParams struct {
	ClusterName   string
	JobID         string
	UserGroups    []string
	CreatedBy     string
	TTLHours      int
	PublicBaseURL string
}

// CreateJobShare 幂等创建 Job 数据分享 token 并组装对外链接。
//
// 幂等由 store 层保证：同 (cluster_name, job_id, canonical user_groups, created_by)
// 且未过期未撤销时复用现有 token。
func CreateJobShare(ctx context.Context, st *store.Store, p CreateShareParams) (*ShareLink, error) {
	row, err := st.CreateShareToken(ctx, p.ClusterName, p.JobID, p.UserGroups, p.CreatedBy, p.TTLHours)
	if err != nil {
		return nil, err
	}
	url := BuildShareURL(p.PublicBaseURL, row.Token)
	return &ShareLink{
		ShareTokenView:  ShareTokenViewFrom(row),
		URL:             url,
		StreamURL:       url + "/stream",
		AvailabilityURL: url + "/availability",
		ProtocolVersion: wsProtocolVersion,
	}, nil
}

// AgentTokenView 是 agent_tokens 行的对外投影（对齐 Python dict(row) 的列名）。
// revoked 输出 0/1；last_used_at 为空时输出 JSON null。
type AgentTokenView struct {
	Username   string `json:"username"`
	Token      string `json:"token"`
	UserGroups string `json:"user_groups"`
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
	if t.Revoked {
		view.Revoked = 1
	}
	if t.LastUsedAt.Valid {
		view.LastUsedAt = t.LastUsedAt.String
	}
	return view
}
