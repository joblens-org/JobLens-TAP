package vizapi

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

func TestExternalCallbackRejectsTransferredBrowserBeforeConsumption(t *testing.T) {
	// 前置：独立浏览器与本地票据服务。
	var exchanges atomic.Int32
	exchange := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"S00","username":"alice"}`))
	}))
	t.Cleanup(exchange.Close)
	env := newExternalEnv(t, exchange.URL, "")
	origin := env.newClient()
	other := env.newClient()
	state := startState(t, origin, "/joblens/detail")
	callback := "/auth/external/callback?ticket=T&state=" + url.QueryEscape(state)
	// 操作：把合法回调转交另一个浏览器。
	rejected := other.request(http.MethodGet, callback, nil, nil)
	// 结果：拒绝且不消耗票据；原浏览器仍能完成，之后不能重放。
	requireStatus(t, rejected, http.StatusBadRequest)
	if exchanges.Load() != 0 {
		t.Fatal("转交回调消耗了票据")
	}
	requireStatus(t, origin.request(http.MethodGet, callback, nil, nil), http.StatusTemporaryRedirect)
	requireStatus(t, origin.request(http.MethodGet, callback, nil, nil), http.StatusBadRequest)
	if exchanges.Load() != 1 {
		t.Fatal("票据交换次数不是一次")
	}
}

func TestExternalBrowserCookieSecurePrefixAndReplay(t *testing.T) {
	exchange := newExchangeServer(t, http.StatusOK, map[string]any{"status": "S00", "username": "alice"})
	env := newExternalEnv(t, exchange.URL, "")
	env.cfg.Viz.CookieSecure = true
	server := httptest.NewTLSServer(http.StripPrefix("/joblens", env.engine))
	t.Cleanup(server.Close)
	env.cfg.Viz.AuthPublicBaseURL = server.URL + "/joblens"
	origin := server.Client()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	origin.Jar = jar
	origin.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	start, err := origin.Get(server.URL + "/joblens/auth/external/start")
	if err != nil {
		t.Fatal(err)
	}
	start.Body.Close()
	location, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if location.Query().Get("redirect") != server.URL+"/joblens/auth/external/callback" {
		t.Fatal("回调前缀丢失")
	}
	cookies := start.Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Path != "/" || cookies[0].Domain != "" || cookies[0].MaxAge != 300 {
		t.Fatal("登录绑定 cookie 安全属性或 TTL 错误")
	}
	callback := server.URL + "/joblens/auth/external/callback?ticket=T&state=" + url.QueryEscape(location.Query().Get("state"))
	other := *origin
	other.Jar = nil
	transferred, err := other.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	transferred.Body.Close()
	if transferred.StatusCode != http.StatusBadRequest {
		t.Fatalf("跨浏览器 status=%d", transferred.StatusCode)
	}
	for _, want := range []int{http.StatusTemporaryRedirect, http.StatusBadRequest} {
		response, err := origin.Get(callback)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("callback status=%d want=%d", response.StatusCode, want)
		}
	}
	response, err := origin.Get(server.URL + "/joblens/auth/me")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("未建立可用会话")
	}
}
