package vizapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestAgentResourcesRequireTokenAndServeOnlyKnownFiles(t *testing.T) {
	env := newShareFaceEnv(t, "dev", nil)
	token := makeAgentToken(env, 720)
	for _, entry := range []struct{ path, marker, contentType string }{
		{"references/observe-long-job.md", "joblens_watch.sh", "text/markdown"},
		{"scripts/joblens_watch.sh", "collect", "text/x-shellscript"},
		{"scripts/joblens_analyze.py", "unflatten", "text/x-python"},
	} {
		rec := env.do(http.MethodGet, "/api/v2/agent/"+token+"/resources/"+entry.path, nil, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), entry.marker) || !strings.HasPrefix(rec.Header().Get("Content-Type"), entry.contentType) || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("resource %s: code=%d headers=%v body=%s", entry.path, rec.Code, rec.Header(), rec.Body.String())
		}
	}
	for _, path := range []string{"scripts/unknown.py", "../guide"} {
		rec := env.do(http.MethodGet, "/api/v2/agent/"+token+"/resources/"+path, nil, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("unexpected resource %s: %d", path, rec.Code)
		}
	}
	url := "/api/v2/agent/" + token + "/resources/scripts/joblens_watch.sh"
	first := env.do(http.MethodGet, url, nil, nil)
	etag := first.Header().Get("ETag")
	second := env.do(http.MethodGet, url, nil, map[string]string{"If-None-Match": etag})
	if etag == "" || second.Code != http.StatusNotModified || second.Body.Len() != 0 {
		t.Errorf("conditional resource: ETag=%q status=%d body=%s", etag, second.Code, second.Body.String())
	}

	rec := env.do(http.MethodGet, "/api/v2/agent/invalid/resources/scripts/joblens_watch.sh", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("invalid token returned %d", rec.Code)
	}
}
