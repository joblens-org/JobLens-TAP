package vizapi

// services_cache_test.go 覆盖 query_services 的进程缓存与失败回退：
//   - TTL 内多请求只打一次 registry；
//   - registry 故障时回退最近一次成功列表（stale-while-error），
//     健康门不因单次抖动全灭；
//   - 从未成功过才维持旧 500 错误形态。

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/joblens/tap/internal/config"
)

// newServicesRegistry 构造可控 registry：成功返回固定 services 列表；
// fail 非 0 时返回指定错误状态码。
func newServicesRegistry(t *testing.T, fail *int32) (*httptest.Server, *int32) {
	t.Helper()
	calls := new(int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(calls, 1)
		if fail != nil && atomic.LoadInt32(fail) != 0 {
			w.WriteHeader(int(atomic.LoadInt32(fail)))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"service_name":"node01.example.com","status":"healthy"}]`))
	}))
	t.Cleanup(srv.Close)
	return srv, calls
}

// newServicesRouter 构造指向该 registry 的 query_services 路由（可覆盖缓存 TTL）。
func newServicesRouter(t *testing.T, registryURL string, ttl time.Duration) *gin.Engine {
	t.Helper()
	cfg := &config.Config{}
	cfg.Viz.AuthMode = "disabled"
	cfg.Viz.RegistryServicesURL = registryURL
	cfg.Viz.Normalize()
	return newTestRouter(t, cfg, func(h *jobHandler) {
		h.servicesCache.ttl = ttl
		h.servicesCache.now = func() time.Time { return time.Now() }
	})
}

// TestQueryServicesCacheWithinTTL：TTL 内两次请求只打一次 registry，响应同构。
func TestQueryServicesCacheWithinTTL(t *testing.T) {
	srv, calls := newServicesRegistry(t, nil)
	r := newServicesRouter(t, srv.URL, time.Minute)

	code, body := doGet(t, r, "/api/v2/joblens/query_services")
	if code != 200 || body["status"] != "200" {
		t.Fatalf("首次请求失败：code=%d body=%v", code, body)
	}
	code, body = doGet(t, r, "/api/v2/joblens/query_services")
	if code != 200 || body["status"] != "200" {
		t.Fatalf("缓存命中请求失败：code=%d body=%v", code, body)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Fatalf("TTL 内应只打一次 registry：%d 次", got)
	}
}

// TestQueryServicesStaleFallbackOnFailure：registry 故障后回退最近成功列表，
// 不再返回 500（健康门不灭）；恢复后重新取新值。
func TestQueryServicesStaleFallbackOnFailure(t *testing.T) {
	var fail int32
	srv, calls := newServicesRegistry(t, &fail)
	r := newServicesRouter(t, srv.URL, time.Millisecond)

	code, body := doGet(t, r, "/api/v2/joblens/query_services")
	if code != 200 || body["status"] != "200" {
		t.Fatalf("首次请求失败：code=%d body=%v", code, body)
	}
	base := atomic.LoadInt32(calls)

	atomic.StoreInt32(&fail, 503)
	time.Sleep(5 * time.Millisecond) // 首条目过期，强制重新取数
	code, body = doGet(t, r, "/api/v2/joblens/query_services")
	if code != 200 || body["status"] != "200" {
		t.Fatalf("registry 故障应回退 stale 而非 500：code=%d body=%v", code, body)
	}
	data, ok := body["data"].([]any)
	if !ok || len(data) != 1 {
		t.Fatalf("stale 数据应保留最近成功列表：%v", body["data"])
	}

	atomic.StoreInt32(&fail, 0)
	time.Sleep(5 * time.Millisecond)
	code, body = doGet(t, r, "/api/v2/joblens/query_services")
	if code != 200 || body["status"] != "200" {
		t.Fatalf("恢复后应重新取数：code=%d body=%v", code, body)
	}
	if got := atomic.LoadInt32(calls); got <= base {
		t.Fatalf("恢复后应再次访问 registry：calls=%d base=%d", got, base)
	}
}

// TestQueryServicesErrorWithoutCache：从未成功过且 registry 故障 → 维持旧 500 错误形态。
func TestQueryServicesErrorWithoutCache(t *testing.T) {
	var fail int32 = 500
	srv, _ := newServicesRegistry(t, &fail)
	r := newServicesRouter(t, srv.URL, time.Minute)

	code, body := doGet(t, r, "/api/v2/joblens/query_services")
	if code != 200 || body["status"] != "500" {
		t.Fatalf("无缓存可用时应保持旧错误形态：code=%d body=%v", code, body)
	}
}
