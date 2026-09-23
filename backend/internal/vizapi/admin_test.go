package vizapi

import (
	"net/http"
	"testing"

	"github.com/joblens/tap/internal/admin"
	"github.com/joblens/tap/internal/auth"
)

func TestAdminOverviewEnforcesSessionAndCSRFBatches(t *testing.T) {
	env := newMiddlewareEnv(t, "passwd", nil)
	svc := admin.New(admin.Dependencies{Store: env.store})
	t.Cleanup(svc.Close)
	RegisterAdminRoutes(env.engine.Group("/api/v2/joblens/admin"), AdminDeps{Service: svc, Config: env.cfg, Auth: env.authStore, Store: env.store})
	anon := env.newClient()
	requireStatus(t, anon.request(http.MethodGet, "/api/v2/joblens/admin/overview", nil, nil), http.StatusUnauthorized)
	user := env.newClient()
	env.sessionCookie(user, auth.User{Username: "alice"})
	requireStatus(t, user.request(http.MethodGet, "/api/v2/joblens/admin/nodes", nil, nil), http.StatusForbidden)
	root := env.newClient()
	env.sessionCookie(root, auth.User{Username: "root", IsAdmin: true})
	for _, path := range []string{"/collection-batches", "/collection-batches/preview"} {
		rec := root.request(http.MethodPost, "/api/v2/joblens/admin"+path, map[string]any{}, nil)
		requireStatus(t, rec, http.StatusForbidden)
	}
	rec := root.request(http.MethodPost, "/api/v2/joblens/admin/collection-batches/preview", map[string]any{}, map[string]string{"X-CSRF-Token": fetchCSRF(t, root)})
	requireStatus(t, rec, http.StatusUnprocessableEntity)
	rec = root.request(http.MethodGet, "/api/v2/joblens/admin/collection-batches", nil, nil)
	requireStatus(t, rec, http.StatusOK)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("admin data must not be cached by shared proxies")
	}
}
