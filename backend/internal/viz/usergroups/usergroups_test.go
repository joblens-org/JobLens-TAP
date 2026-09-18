package usergroups

// usergroups_test.go 移植 legacy/backend/services/user_groups.py 的行为断言，
// 重点覆盖 _effective_user_groups 的越权防护（非 admin 不得跨组路由）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
)

func TestStringList(t *testing.T) {
	if got := StringList("juno"); !reflect.DeepEqual(got, []string{"juno"}) {
		t.Fatalf("string: %v", got)
	}
	got := StringList([]any{"a", 1, 2.5, true, nil, map[string]any{}})
	want := []string{"a", "1", "2.5", "True"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("seq: got=%v want=%v", got, want)
	}
	if got := StringList(42); len(got) != 0 {
		t.Fatalf("scalar: %v", got)
	}
	if got := StringList([]string{"x", "y"}); !reflect.DeepEqual(got, []string{"x", "y"}) {
		t.Fatalf("[]string: %v", got)
	}
}

func TestParseGroupParam(t *testing.T) {
	if got := ParseGroupParam(""); got != nil {
		t.Fatalf("empty should be nil, got %v", got)
	}
	got := ParseGroupParam(" lhaaso , , juno ")
	if !reflect.DeepEqual(got, []string{"lhaaso", "juno"}) {
		t.Fatalf("got=%v", got)
	}
	// 非空输入但全为分隔符 → 非 nil 空切片（保留 Python `is not None` 语义）。
	got = ParseGroupParam(",")
	if got == nil || len(got) != 0 {
		t.Fatalf("got=%v", got)
	}
}

func TestDedupeGroups(t *testing.T) {
	got := DedupeGroups([]string{" juno ", "lhaaso", "juno", "", "  "})
	if !reflect.DeepEqual(got, []string{"juno", "lhaaso"}) {
		t.Fatalf("got=%v", got)
	}
}

func TestGroupsResponse(t *testing.T) {
	got := GroupsResponse([]string{"lhaaso", "juno"}, "ihep_condor")
	want := []GroupInfo{
		{Group: "lhaaso", ClusterName: "ihep_condor"},
		{Group: "juno", ClusterName: "ihep_condor"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got=%v", got)
	}
}

func TestSessionGroups(t *testing.T) {
	if got := SessionGroups(nil); got != nil {
		t.Fatalf("nil user should give nil, got %v", got)
	}
	user := &store.SessionUser{Groups: []string{"a"}}
	got := SessionGroups(user)
	if !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("got=%v", got)
	}
	got[0] = "mutated"
	if user.Groups[0] != "a" {
		t.Fatal("SessionGroups 应返回副本")
	}
}

func TestEffectiveUserGroupsNonAdminCannotElevate(t *testing.T) {
	// 越权防护：非 admin 即使显式传入 user_groups / target_username，也必须回退会话组。
	session := []string{"mygroup"}
	target := "bob"
	got, err := EffectiveUserGroups(nil, session, "alice", false, &target, []string{"evil"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, session) {
		t.Fatalf("非 admin 越权未被阻止：got=%v", got)
	}
}

func TestEffectiveUserGroupsAdminExplicitOverride(t *testing.T) {
	got, err := EffectiveUserGroups(nil, []string{"session"}, "alice", true, nil, []string{"explicit"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"explicit"}) {
		t.Fatalf("got=%v", got)
	}
	// 显式空列表（非 nil）同样覆盖，对齐 `explicit_groups is not None`。
	got, err = EffectiveUserGroups(nil, []string{"session"}, "alice", true, nil, []string{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("got=%v", got)
	}
}

func TestEffectiveUserGroupsAdminTargetQueriesRemote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "S00",
			"data":   map[string]any{"groups": []string{"bob-group", "shared"}},
		})
	}))
	defer srv.Close()

	cfg := &config.VizConfig{UserGroupsURL: srv.URL, AuthServiceSecret: "sec", UserGroupsSource: "http"}
	target := "bob"
	got, err := EffectiveUserGroups(cfg, []string{"alice-group"}, "alice", true, &target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"bob-group", "shared"}) {
		t.Fatalf("got=%v", got)
	}
}

func TestEffectiveUserGroupsAdminSameTargetFallsBackToSession(t *testing.T) {
	target := "alice"
	got, err := EffectiveUserGroups(nil, []string{"alice-group"}, "alice", true, &target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"alice-group"}) {
		t.Fatalf("got=%v", got)
	}
}

func TestHTTPUserGroupsDedupes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-FastINK-Service-Secret") != "sec" {
			t.Errorf("missing service secret header")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "S00",
			"data":   map[string]any{"groups": []any{"lhaaso", "juno", "lhaaso"}},
		})
	}))
	defer srv.Close()

	cfg := &config.VizConfig{UserGroupsURL: srv.URL, AuthServiceSecret: "sec"}
	got, err := HTTPUserGroups(cfg, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"lhaaso", "juno"}) {
		t.Fatalf("got=%v", got)
	}
}

func TestHTTPUserGroupsMissingConfig(t *testing.T) {
	if _, err := HTTPUserGroups(&config.VizConfig{}, "alice"); err != ErrMissingHTTPConfig {
		t.Fatalf("err=%v", err)
	}
}

func TestHTTPUserGroupsNonSuccessStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "E01", "msg": "boom"})
	}))
	defer srv.Close()
	cfg := &config.VizConfig{UserGroupsURL: srv.URL, AuthServiceSecret: "sec"}
	_, err := HTTPUserGroups(cfg, "alice")
	if err == nil || err.Error() != "boom" {
		t.Fatalf("err=%v", err)
	}
}

func TestLinuxUserGroupsDedupes(t *testing.T) {
	cfg := &config.VizConfig{UserGroupsCommand: "printf 'lhaaso juno lhaaso'"}
	got, err := LinuxUserGroups(cfg, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"lhaaso", "juno"}) {
		t.Fatalf("got=%v", got)
	}
}

func TestLinuxUserGroupsFailure(t *testing.T) {
	cfg := &config.VizConfig{UserGroupsCommand: "false"}
	if _, err := LinuxUserGroups(cfg, "alice"); err == nil {
		t.Fatal("expected error")
	}
}

func TestLinuxUserGroupsEmptyCommand(t *testing.T) {
	if _, err := LinuxUserGroups(&config.VizConfig{}, "alice"); err != ErrEmptyCommand {
		t.Fatalf("err=%v", err)
	}
}

func TestRemoteUserGroupsSourceSelection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "S00", "data": map[string]any{"groups": []any{"http-group"}}})
	}))
	defer srv.Close()

	httpCfg := &config.VizConfig{UserGroupsURL: srv.URL, AuthServiceSecret: "sec", UserGroupsSource: "http"}
	got, err := RemoteUserGroups(httpCfg, "alice")
	if err != nil || !reflect.DeepEqual(got, []string{"http-group"}) {
		t.Fatalf("http: got=%v err=%v", got, err)
	}

	linuxCfg := &config.VizConfig{UserGroupsSource: "linux", UserGroupsCommand: "printf 'linux-group'"}
	got, err = RemoteUserGroups(linuxCfg, "alice")
	if err != nil || !reflect.DeepEqual(got, []string{"linux-group"}) {
		t.Fatalf("linux: got=%v err=%v", got, err)
	}
}
