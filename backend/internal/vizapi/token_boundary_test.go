package vizapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/joblens/tap/internal/auth"
)

func TestAgentTokenHidesAdminSnapshotFromOrdinarySession(t *testing.T) {
	env := newAuthEnv(t, "external_ticket", nil)
	h := &shareHandler{deps: ShareDeps{Store: env.store}, authDeps: AuthDeps{Config: env.cfg, Auth: env.authStore}}
	env.engine.GET("/api/v2/joblens/agent-token", h.getAgentToken)
	row, err := env.store.UpsertAgentToken(context.Background(), "alice", nil, 24, true)
	if err != nil {
		t.Fatal(err)
	}
	client := env.newClient()
	env.sessionCookie(client, auth.User{Username: "alice"})
	res := client.request(http.MethodGet, "/api/v2/joblens/agent-token", nil, nil)
	requireStatus(t, res, http.StatusForbidden)
	saved, err := env.store.GetAgentToken(context.Background(), "alice")
	if err != nil || saved.Token != row.Token || !saved.IsAdmin {
		t.Fatal("管理员快照被修改")
	}
	env.sessionCookie(client, auth.User{Username: "alice", IsAdmin: true})
	requireStatus(t, client.request(http.MethodGet, "/api/v2/joblens/agent-token", nil, nil), http.StatusOK)
}

func TestAgentTokenMutationsRequireSessionCSRF(t *testing.T) {
	for _, mode := range []string{"external_ticket", "legacy_compat", "passwd", "oidc"} {
		t.Run(mode, func(t *testing.T) {
			env := newAuthEnv(t, mode, nil)
			h := &shareHandler{deps: ShareDeps{Store: env.store}, authDeps: AuthDeps{Config: env.cfg, Auth: env.authStore}}
			env.engine.POST("/api/v2/joblens/agent-token", h.upsertAgentToken)
			env.engine.DELETE("/api/v2/joblens/agent-token", h.revokeAgentToken)
			client := env.newClient()
			_, csrf := env.sessionCookie(client, auth.User{Username: "alice"})
			for _, method := range []string{http.MethodPost, http.MethodDelete} {
				requireStatus(t, client.request(method, "/api/v2/joblens/agent-token", nil, nil), http.StatusForbidden)
				requireStatus(t, client.request(method, "/api/v2/joblens/agent-token", nil, map[string]string{"X-CSRF-Token": "wrong"}), http.StatusForbidden)
				requireStatus(t, client.request(method, "/api/v2/joblens/agent-token", nil, map[string]string{"X-CSRF-Token": csrf}), http.StatusOK)
			}
		})
	}
}
