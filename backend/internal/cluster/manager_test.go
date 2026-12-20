package cluster

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestEnabledMetas 验证 EnabledMetas 只返回启用且通过 es_url 校验的集群元数据
func TestEnabledMetas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"clusters":[
			{"cluster_name":"a","cluster_type":"condor","tags":["t1"],"enabled":true,"extra":{"es_url":"http://es-a"}},
			{"cluster_name":"b","cluster_type":"condor","tags":[],"enabled":false,"extra":{"es_url":"http://es-b"}}
		],"total":2}`)
	}))
	defer srv.Close()

	mgr := NewManager(srv.URL, time.Minute)
	if err := mgr.InitialFetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	metas := mgr.EnabledMetas()
	if len(metas) != 1 || metas[0].Name != "a" {
		t.Fatalf("EnabledMetas = %v, want only [a]", metas)
	}
}
