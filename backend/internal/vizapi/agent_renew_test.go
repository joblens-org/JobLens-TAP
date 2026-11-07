package vizapi

// agent_renew_test.go 覆盖访问令牌面自续期端点 POST /agent/{token}/renew：
//   - 有效 token 续期：expires_at 前移到 now+TTL，token 值/user_groups 快照不变；
//   - 过期/撤销 token 不可续期（410，统一认证中间件拦截——过期后自续期等于
//     永久凭证， revoked 语义优先于续期）；
//   - 续期不缩短既有有效期（TTL 调小或已由更长 TTL 签发时取 max）。

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/joblens/tap/internal/store"
)

// TestAgentRenewExtendsExpiry：有效 token renew → 200 + expires_at 前移，
// token 值与 user_groups 快照保持不变。
func TestAgentRenewExtendsExpiry(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 1) // 1 小时后过期
	before, err := env.st.GetAgentTokenByToken(context.Background(), token)
	if err != nil || before == nil {
		t.Fatalf("GetAgentTokenByToken: %v %v", before, err)
	}

	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/renew", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeJSONBody(t, rec)
	if body["status"] != "renewed" {
		t.Fatalf("status 字段：%v", body)
	}
	expiresAt, _ := body["expires_at"].(string)
	if expiresAt == "" {
		t.Fatalf("expires_at 缺失：%v", body)
	}

	after, err := env.st.GetAgentTokenByToken(context.Background(), token)
	if err != nil || after == nil {
		t.Fatalf("re-read: %v %v", after, err)
	}
	if after.ExpiresAt != expiresAt {
		t.Fatalf("响应与库中 expires_at 不一致：%q vs %q", expiresAt, after.ExpiresAt)
	}
	// 续期 = now + 720h（env 配置 TTL）；1h 的旧值必须被显著前移。
	newExp, err := time.Parse(time.RFC3339, after.ExpiresAt)
	if err != nil {
		t.Fatalf("expires_at 非法：%q %v", after.ExpiresAt, err)
	}
	if remaining := time.Until(newExp); remaining < 700*time.Hour {
		t.Fatalf("续期后剩余应接近 720h，实际 %v", remaining)
	}
	if after.Token != before.Token {
		t.Fatal("续期不得轮换 token 值")
	}
	if after.UserGroups != before.UserGroups || after.IsAdmin != before.IsAdmin {
		t.Fatal("续期不得改动 user_groups/is_admin 快照")
	}
}

// TestAgentRenewExpiredToken410：过期 token 无法自续期（410）。
func TestAgentRenewExpiredToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, -1)
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/renew", nil, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("过期 token 续期应 410，status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// TestAgentRenewRevokedToken410：撤销优先于续期（410）。
func TestAgentRenewRevokedToken410(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	if err := env.st.RevokeAgentToken(context.Background(), "dev-user"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	rec := env.do(http.MethodPost, "/api/v2/agent/"+token+"/renew", nil, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("撤销 token 续期应 410，status=%d", rec.Code)
	}
}

// TestRenewAgentTokenNeverShortens（store 层）：既有有效期更远时续期不缩短。
func TestRenewAgentTokenNeverShortens(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 2000) // 远超 env 的 720h TTL
	row, err := env.st.GetAgentTokenByToken(context.Background(), token)
	if err != nil || row == nil {
		t.Fatalf("read: %v", err)
	}
	updated, err := env.st.RenewAgentToken(context.Background(), token, 720)
	if err != nil || updated == nil {
		t.Fatalf("RenewAgentToken: %v %v", updated, err)
	}
	if updated.ExpiresAt != row.ExpiresAt {
		t.Fatalf("续期不得缩短既有有效期：old=%s new=%s", row.ExpiresAt, updated.ExpiresAt)
	}
	var _ *store.AgentToken = updated
}
