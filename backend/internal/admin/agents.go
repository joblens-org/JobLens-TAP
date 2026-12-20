package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type registryNamespace struct{ ClusterName, Tag, Type string }
type registryService struct {
	namespaces []registryNamespace
	ID         string `json:"service_id"`
	Host       string `json:"host"`
	BaseURL    string `json:"base_url"`
	Status     string `json:"status"`
	Metadata   struct {
		Clusters []struct {
			Name string `json:"name"`
			Tag  string `json:"tag"`
			Type string `json:"type"`
		} `json:"cluster_discovery"`
	} `json:"metadata"`
}
type nodeObservation struct {
	at                 time.Time
	diagnostics        Diagnostics
	registrations      []map[string]any
	registrationStatus string
}
type hardwareObservation struct {
	at       time.Time
	hardware Hardware
}

func (s *Service) request(ctx context.Context, method, endpoint string, body any, out any, token string) (int, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return 0, fmt.Errorf("invalid service endpoint")
	}
	var reader io.Reader
	if body != nil {
		b, e := json.Marshal(body)
		if e != nil {
			return 0, e
		}
		reader = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if e != nil {
		return 0, e
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(service.AgentTokenHeader, token)
	}
	resp, e := s.client.Do(req)
	if e != nil {
		return 0, fmt.Errorf("service request unavailable: %w", e)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("service returned HTTP %d", resp.StatusCode)
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
	if e != nil {
		return resp.StatusCode, e
	}
	if len(data) > 8<<20 {
		return resp.StatusCode, fmt.Errorf("service response exceeds 8 MiB")
	}
	if e = json.Unmarshal(data, out); e != nil {
		return resp.StatusCode, fmt.Errorf("invalid service response")
	}
	return resp.StatusCode, nil
}
func (s *Service) listServices(ctx context.Context) ([]registryService, error) {
	if s.deps.RegistryURL == "" {
		return nil, fmt.Errorf("service registry is not configured")
	}
	var result []registryService
	_, e := s.request(ctx, http.MethodGet, strings.TrimRight(s.deps.RegistryURL, "/")+"/services", nil, &result, "")
	return result, e
}

// nodeGate 串行同一主机的操作，等待节点锁时也遵守请求期限。
type nodeGate chan struct{}

func (g nodeGate) Lock()   { g <- struct{}{} }
func (g nodeGate) Unlock() { <-g }
func (g nodeGate) LockContext(ctx context.Context) bool {
	select {
	case g <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}
func (s *Service) nodeLock(id string) nodeGate {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.nodeLocks[id]
	if m == nil {
		m = make(nodeGate, 1)
		s.nodeLocks[id] = m
	}
	return m
}
func serviceURL(n Node, path string) string {
	if len(n.endpoints) == 0 {
		return ""
	}
	return strings.TrimRight(n.endpoints[0].BaseURL, "/") + path
}
func (s *Service) diagnostic(ctx context.Context, n Node, path string) Diagnostic {
	var data map[string]any
	status, e := s.request(ctx, http.MethodGet, serviceURL(n, path), nil, &data, s.clusterToken(nodeCluster(n)))
	if e != nil {
		state := "unavailable"
		if status == 404 || status == 501 {
			state = "unsupported"
		}
		return Diagnostic{Status: state, Error: e.Error()}
	}
	switch data["status"] {
	case "error", "unhealthy":
		return Diagnostic{Status: "error", Error: "Agent reported an error"}
	}
	if len(data) == 0 {
		return Diagnostic{Status: "unknown", Error: "Agent returned no status"}
	}
	return Diagnostic{Status: "ok", Data: data}
}
func (s *Service) observeNode(ctx context.Context, n *Node, force bool) {
	lock := s.nodeLock(n.ID)
	if !lock.LockContext(ctx) {
		n.registrationStatus = "unknown"
		d := Diagnostic{Status: "unavailable", Error: "节点正忙或请求已超时"}
		n.Diagnostics = Diagnostics{RPC: d, Collectors: d, Writers: d}
		return
	}
	defer lock.Unlock()
	s.observeNodeLocked(ctx, n, force)
}
func (s *Service) observeNodeLocked(ctx context.Context, n *Node, force bool) {
	now := s.now()
	s.mu.Lock()
	cached, ok := s.observations[observationKey(*n)]
	s.mu.Unlock()
	if !force && ok && now.Sub(cached.at) < time.Minute {
		n.Diagnostics = cached.diagnostics
		n.registrations = cached.registrations
		n.registrationStatus = cached.registrationStatus
		return
	}
	d := Diagnostics{RPC: s.diagnostic(ctx, *n, "/joblens/rpc/health"), Collectors: s.diagnostic(ctx, *n, "/joblens/collectors/status"), Writers: s.diagnostic(ctx, *n, "/joblens/writers/perf")}
	var result struct {
		Status string           `json:"status"`
		Jobs   []map[string]any `json:"jobs"`
	}
	_, err := s.request(ctx, http.MethodGet, serviceURL(*n, "/joblens/jobs"), nil, &result, s.clusterToken(nodeCluster(*n)))
	state := "ok"
	if err != nil || result.Status == "error" || result.Jobs == nil {
		state = "unknown"
	}
	cached = nodeObservation{at: now, diagnostics: d, registrations: result.Jobs, registrationStatus: state}
	s.mu.Lock()
	s.observations[observationKey(*n)] = cached
	s.mu.Unlock()
	n.Diagnostics = d
	n.registrations = result.Jobs
	n.registrationStatus = state
}
func (s *Service) agentHardware(ctx context.Context, n Node) Hardware {
	lock := s.nodeLock(n.ID)
	if !lock.LockContext(ctx) {
		return Hardware{Source: "unknown"}
	}
	defer lock.Unlock()
	now := s.now()
	s.mu.Lock()
	c, ok := s.hardware[n.ID]
	s.mu.Unlock()
	if ok && now.Sub(c.at) < time.Hour {
		return c.hardware
	}
	var raw map[string]any
	_, err := s.request(ctx, http.MethodGet, serviceURL(n, "/utils/hardware_info"), nil, &raw, s.clusterToken(nodeCluster(n)))
	h := Hardware{Source: "unknown"}
	if err == nil {
		h = HardwareFromAgent(raw)
	}
	s.mu.Lock()
	s.hardware[n.ID] = hardwareObservation{at: now, hardware: h}
	s.mu.Unlock()
	return h
}
func mergeHardware(base, fallback Hardware) Hardware {
	used := false
	if base.CPUModel == "" && fallback.CPUModel != "" {
		base.CPUModel = fallback.CPUModel
		used = true
	}
	if base.CPUArch == "" && fallback.CPUArch != "" {
		base.CPUArch = fallback.CPUArch
		used = true
	}
	if base.PhysicalCores == nil && fallback.PhysicalCores != nil {
		base.PhysicalCores = fallback.PhysicalCores
		used = true
	}
	if base.Threads == nil && fallback.Threads != nil {
		base.Threads = fallback.Threads
		used = true
	}
	if base.SystemMemoryBytes == nil && fallback.SystemMemoryBytes != nil {
		base.SystemMemoryBytes = fallback.SystemMemoryBytes
		used = true
	}
	if base.GPUs == nil && fallback.GPUs != nil {
		base.GPUs = fallback.GPUs
		used = true
	}
	if used {
		if base.Source == "inventory" {
			base.Source = "mixed"
		} else {
			base.Source = fallback.Source
			base.UpdatedAt = fallback.UpdatedAt
		}
	}
	if base.Source == "" {
		base.Source = "unknown"
	}
	return base
}
// nodeCluster 取节点首个集群名（registry 元数据缺失时返回空串，等价不注入）。
func nodeCluster(n Node) string {
	if len(n.ClusterNames) == 0 {
		return ""
	}
	return n.ClusterNames[0]
}

func (s *Service) registryNodes(services []registryService) []Node {
	byHost := map[string]*Node{}
	clusters := s.clusters()
	for _, a := range services {
		host := NormalizeHost(a.Host)
		if host == "" {
			continue
		}
		n := byHost[host]
		if n == nil {
			n = &Node{ID: identity(host), Hostname: host, ClusterNames: []string{}, Tags: []string{}, CollectionStatus: "unknown", ConfigMatch: "missing", Status: "unknown", Hardware: Hardware{Source: "unknown"}}
			byHost[host] = n
		}
		a.namespaces = nil
		for _, c := range a.Metadata.Clusters {
			if c.Tag == "" || c.Type == "" {
				continue
			}
			matched := -1
			for i, info := range clusters {
				if strings.EqualFold(info.Type, c.Type) && contains(info.Tags, c.Tag) {
					if matched >= 0 {
						matched = -2
						break
					}
					matched = i
				}
			}
			if matched < 0 {
				continue
			}
			info := clusters[matched]
			a.namespaces = append(a.namespaces, registryNamespace{ClusterName: info.Name, Tag: c.Tag, Type: strings.ToLower(info.Type)})
			n.ClusterNames = appendUnique(n.ClusterNames, info.Name)
			n.Tags = appendUnique(n.Tags, c.Tag)
		}
		n.endpoints = append(n.endpoints, a)
	}
	result := make([]Node, 0, len(byHost))
	for _, n := range byHost {
		sort.Slice(n.endpoints, func(i, j int) bool {
			rank := func(v string) int {
				if v == "healthy" {
					return 0
				}
				if v == "unhealthy" {
					return 1
				}
				return 2
			}
			a, b := n.endpoints[i], n.endpoints[j]
			if rank(a.Status) != rank(b.Status) {
				return rank(a.Status) < rank(b.Status)
			}
			return a.ID < b.ID
		})
		n.Status = n.endpoints[0].Status
		if n.Status == "" {
			n.Status = "unknown"
		}
		sort.Strings(n.ClusterNames)
		sort.Strings(n.Tags)
		result = append(result, *n)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Hostname < result[j].Hostname })
	return result
}
func contains(a []string, v string) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}
func appendUnique(a []string, v string) []string {
	if v != "" && !contains(a, v) {
		return append(a, v)
	}
	return a
}
func hostIndex(nodes []Node, host string) int {
	host = NormalizeHost(host)
	if host == "" {
		return -1
	}
	if strings.Contains(host, ".") || strings.Contains(host, ":") {
		for i := range nodes {
			if NormalizeHost(nodes[i].Hostname) == host {
				return i
			}
		}
		return -1
	}
	short := strings.SplitN(host, ".", 2)[0]
	match := -1
	for i := range nodes {
		if strings.SplitN(nodes[i].Hostname, ".", 2)[0] == short {
			if match != -1 {
				return -1
			}
			match = i
		}
	}
	return match
}

// observationKey 防止同一主机的不同命名空间服务共享注册证据。
func observationKey(n Node) string {
	if len(n.endpoints) == 0 {
		return identity(n.ID, "no-endpoint")
	}
	a := n.endpoints[0]
	return identity(n.ID, a.ID, a.BaseURL)
}

// nodeForJob 只选择经管理集群 type+tag 唯一确认的注册服务。
func nodeForJob(n Node, j jobs.AdminJob) (Node, bool) {
	endpoints := []registryService{}
	for _, a := range n.endpoints {
		for _, ns := range a.namespaces {
			if ns.ClusterName == j.ClusterName && ns.Tag == j.Tag && strings.EqualFold(ns.Type, j.ClusterType) {
				endpoints = append(endpoints, a)
				break
			}
		}
	}
	if len(endpoints) == 0 {
		return Node{}, false
	}
	sort.SliceStable(endpoints, func(i, j int) bool {
		rank := func(status string) int {
			switch status {
			case "healthy":
				return 0
			case "unhealthy":
				return 1
			default:
				return 2
			}
		}
		a, b := endpoints[i], endpoints[j]
		if rank(a.Status) != rank(b.Status) {
			return rank(a.Status) < rank(b.Status)
		}
		return a.ID < b.ID
	})
	previous := observationKey(n)
	n.endpoints = endpoints
	n.Status = endpoints[0].Status
	if observationKey(n) != previous {
		n.Diagnostics = Diagnostics{RPC: Diagnostic{Status: "pending"}, Collectors: Diagnostic{Status: "pending"}, Writers: Diagnostic{Status: "pending"}}
		n.registrations = nil
		n.registrationStatus = "unknown"
	}
	return n, true
}
