// Package usergroups 用户组解析服务。
//
// 移植权威：legacy/backend/services/user_groups.py。从 session / 外部 HTTP /
// Linux 命令三来源解析用户组，并按 admin 权限计算「有效用户组」——非 admin
// 禁止用显式 user_groups 参数覆盖会话组，防止跨组路由越权（CWE-639）。
//
// 与 Python 基线的逐条对齐：
//   - StringList       ↔ _string_list（str → [s]；序列仅取 str/number/bool 并 str()）
//   - ParseGroupParam  ↔ _parse_group_param（空 → nil；否则 split(",") 去空项）
//   - DedupeGroups     ↔ _dedupe_groups（strip + 保持首次出现顺序去重）
//   - GroupsResponse   ↔ _groups_response（[{group, cluster_name}]）
//   - SessionGroups    ↔ _session_groups
//   - HTTPUserGroups   ↔ _http_user_groups（POST + X-FastINK-Service-Secret，verify=False）
//   - LinuxUserGroups  ↔ _linux_user_groups（shlex + subprocess，timeout=10s）
//   - RemoteUserGroups ↔ _remote_user_groups（source=linux 走命令，否则 HTTP）
//   - EffectiveUserGroups ↔ _effective_user_groups（越权防护逐条保留）
package usergroups

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/store"
)

// GroupInfo 是 _groups_response 的单个元素。字段顺序与 JSON 键名对齐 Python dict
// {"group": ..., "cluster_name": ...}（用 struct 而非 map 以保留键序）。
type GroupInfo struct {
	Group       string `json:"group"`
	ClusterName string `json:"cluster_name"`
}

// ErrMissingHTTPConfig 对齐 _http_user_groups 的 RuntimeError：
// 远端用户组查询所需的 URL / service_secret 未配置。
var ErrMissingHTTPConfig = errors.New("External user group query configuration is missing")

// ErrEmptyCommand 对齐 get_auth_user_groups_command 的空命令 RuntimeError。
var ErrEmptyCommand = errors.New("JOBLENS_AUTH_USER_GROUPS_COMMAND 不能为空")

// StringList 对齐 _string_list：字符串 → [s]；序列 → 仅保留 str / int / float / bool
// 并转字符串；其余 → 空。bool 按 Python str() 输出 "True"/"False"（bool 是 int 子类）。
func StringList(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			switch item.(type) {
			case string, bool, int, int64, float64, json.Number:
				out = append(out, pythonStr(item))
			}
		}
		return out
	default:
		return []string{}
	}
}

// ParseGroupParam 对齐 _parse_group_param：空串/空值 → nil（表示「未提供」，
// 与显式空列表区分）；否则按逗号切分、去首尾空白、丢弃空项。注意返回值可能是
// 非 nil 的空切片（如输入 ","），以保留 Python `is not None` 语义。
func ParseGroupParam(value string) []string {
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, item := range parts {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// DedupeGroups 对齐 _dedupe_groups：逐项 strip，丢弃空项，保持首次出现顺序去重。
func DedupeGroups(groups []string) []string {
	seen := make(map[string]struct{}, len(groups))
	result := make([]string, 0, len(groups))
	for _, group := range groups {
		name := strings.TrimSpace(group)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	return result
}

// GroupsResponse 对齐 _groups_response：把组名列表包装为 [{group, cluster_name}]。
func GroupsResponse(groups []string, clusterName string) []GroupInfo {
	out := make([]GroupInfo, 0, len(groups))
	for _, group := range groups {
		out = append(out, GroupInfo{Group: group, ClusterName: clusterName})
	}
	return out
}

// SessionGroups 对齐 _session_groups：无用户 → nil；否则返回会话组副本。
func SessionGroups(user *store.SessionUser) []string {
	if user == nil {
		return nil
	}
	return append([]string(nil), user.Groups...)
}

// HTTPUserGroups 对齐 _http_user_groups：POST 远端用户组接口，带 service_secret
// 双写（body + X-FastINK-Service-Secret 头），TLS 跳过校验、超时 10s。
func HTTPUserGroups(cfg *config.VizConfig, username string) ([]string, error) {
	if cfg == nil {
		return nil, ErrMissingHTTPConfig
	}
	url := cfg.UserGroupsURL
	secret := cfg.AuthServiceSecret
	if url == "" || secret == "" {
		return nil, ErrMissingHTTPConfig
	}
	body, err := json.Marshal(map[string]string{
		"username":       username,
		"service_secret": secret,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-FastINK-Service-Secret", secret)

	resp, err := insecureGroupClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("user group query HTTP %d", resp.StatusCode)
	}

	dec := json.NewDecoder(resp.Body)
	dec.UseNumber() // 整数按 json.Number 保留 "1" 而非 float64 的 "1"（对齐 Python json 整数）
	payload := map[string]any{}
	if err := dec.Decode(&payload); err != nil {
		return nil, err
	}
	// 对齐 str(payload.get("status", "S00")) != "S00"：缺省视为 S00。
	status := "S00"
	if value, ok := payload["status"]; ok && value != nil {
		status = pythonStr(value)
	}
	if status != "S00" {
		msg := "User group query failed"
		if value, ok := payload["msg"]; ok && value != nil {
			msg = pythonStr(value)
		}
		return nil, errors.New(msg)
	}
	data, _ := payload["data"].(map[string]any)
	if data == nil {
		return nil, nil
	}
	return DedupeGroups(StringList(data["groups"])), nil
}

// LinuxUserGroups 对齐 _linux_user_groups：shlex 命令模板（{username} 占位）+
// 10s 超时；失败时用 stderr → stdout → 默认文案作为 detail。
func LinuxUserGroups(cfg *config.VizConfig, username string) ([]string, error) {
	if cfg == nil {
		return nil, ErrEmptyCommand
	}
	command := strings.TrimSpace(cfg.UserGroupsCommand)
	if command == "" {
		return nil, ErrEmptyCommand
	}
	parts, err := splitCommand(command)
	if err != nil {
		return nil, err
	}
	for i := range parts {
		parts[i] = strings.ReplaceAll(parts[i], "{username}", username)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, parts[0], parts[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail == "" {
			detail = "Linux user group query failed"
		}
		return nil, errors.New(detail)
	}
	return DedupeGroups(strings.Fields(stdout.String())), nil
}

// RemoteUserGroups 对齐 _remote_user_groups：source=linux 走 Linux 命令，否则 HTTP。
func RemoteUserGroups(cfg *config.VizConfig, username string) ([]string, error) {
	if cfg != nil && cfg.UserGroupsSource == "linux" {
		return LinuxUserGroups(cfg, username)
	}
	return HTTPUserGroups(cfg, username)
}

// EffectiveUserGroups 对齐 _effective_user_groups，越权防护逐条保留：
//
//  1. admin 且显式提供 explicitGroups（非 nil，允许空列表）→ 直接采用；
//  2. admin 且 targetUsername 非空且不同于本人 → 查询目标的远端用户组；
//  3. 其余（含非 admin 传入 explicitGroups / targetUsername）→ 会话组，
//     非 admin 无法借此跨组路由（CWE-639）。
//
// sessionGroups 由调用方从已解析会话取得（等价 _session_groups(request)）。
func EffectiveUserGroups(
	cfg *config.VizConfig,
	sessionGroups []string,
	username string,
	isAdmin bool,
	targetUsername *string,
	explicitGroups []string,
) ([]string, error) {
	if isAdmin && explicitGroups != nil {
		return explicitGroups, nil
	}
	if isAdmin && targetUsername != nil && *targetUsername != "" && *targetUsername != username {
		return RemoteUserGroups(cfg, *targetUsername)
	}
	return sessionGroups, nil
}

// insecureGroupClient 返回远端用户组查询专用客户端：TLS 跳过校验（verify=False），
// 超时 10s（对齐 requests timeout=10）。独立实例避免污染连接池语义。
//
// 部署约束（2026-11 已确认）：该接口与票据交换共用 ink 证书、以 IP 访问，
// 当前无法提供匹配的 CA/SNI，故沿用 legacy verify=False，属已知接受风险；
// 端点未来可提供可验证证书后应改为校验证书。
func insecureGroupClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // 部署约束：ink 证书 + IP 访问，暂无可用 CA/SNI
		},
	}
}

// pythonStr 复刻 Python str() 的常见标量形态（bool 首字母大写）。
func pythonStr(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case json.Number:
		return v.String()
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return ""
	}
}

// splitCommand 近似 Python shlex.split 的空白分割：支持单/双引号成组与反斜杠转义；
// 引号不配对报错。仅服务于用户组命令模板，覆盖常见 path/含空格参数场景。
func splitCommand(raw string) ([]string, error) {
	var (
		tokens   []string
		cur      strings.Builder
		inSingle bool
		inDouble bool
		escaped  bool
		hasToken bool
	)
	for _, r := range raw {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			hasToken = true
		case r == '\\' && !inSingle:
			escaped = true
			hasToken = true
		case r == '\'' && !inDouble:
			inSingle = !inSingle
			hasToken = true
		case r == '"' && !inSingle:
			inDouble = !inDouble
			hasToken = true
		case unicode.IsSpace(r) && !inSingle && !inDouble:
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteRune(r)
			hasToken = true
		}
	}
	if inSingle || inDouble {
		return nil, errors.New("unbalanced quotes in user group command")
	}
	if escaped {
		cur.WriteRune('\\')
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	if len(tokens) == 0 {
		return nil, ErrEmptyCommand
	}
	return tokens, nil
}
