package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var condorRemoteHost = regexp.MustCompile(`^slot[\w.]+@([A-Za-z0-9][A-Za-z0-9.-]*)$`)

// ProfileNodeURL 使用调度器返回的 RemoteHost，不尝试备用主机或猜测端口。
// 缺少唯一、健康且与请求主机一致的注册记录时，不能在任意节点启动观测。
func (c *ServiceRegistryClient) ProfileNodeURL(ctx context.Context, remoteHost string) (string, error) {
	match := condorRemoteHost.FindStringSubmatch(remoteHost)
	if match == nil || c.baseURL == "" {
		return "", errors.New("profile target unavailable")
	}
	host := match[1]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.baseURL, "/")+"/services/by-host/"+host, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("profile registry unavailable")
	}
	var list []ServiceInfo
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || json.Unmarshal(raw, &list) != nil {
		return "", errors.New("invalid registry response")
	}
	base := ""
	for _, item := range list {
		if item.Status != "healthy" || item.Host != host {
			continue
		}
		u, err := url.Parse(item.BaseURL)
		if err != nil || u.User != nil || u.Hostname() != host || (u.Scheme != "http" && u.Scheme != "https") || item.Port < 1 || item.Port > 65535 || u.Port() != strconv.Itoa(item.Port) || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return "", errors.New("invalid profile route")
		}
		if base != "" {
			return "", errors.New("ambiguous profile route")
		}
		base = u.Scheme + "://" + u.Host
	}
	if base == "" {
		return "", errors.New("no healthy profile target")
	}
	return base, nil
}
