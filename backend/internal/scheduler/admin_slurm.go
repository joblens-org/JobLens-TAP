package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func (p *SlurmRestdProvider) QueryAdmin(ctx context.Context, filter AdminJobFilter) (AdminSnapshot, error) {
	if filter.Active() {
		return AdminSnapshot{}, fmt.Errorf("HepJob ClassAd filters apply only to Condor jobs")
	}
	endpoint := strings.TrimRight(p.baseURL, "/") + "/slurm/" + p.apiVersion
	data, err := adminHTTPGet(ctx, p.client, endpoint+"/jobs")
	if err != nil {
		return AdminSnapshot{}, err
	}
	jobs, err := adminDecodeSlurmJobs(data)
	if err != nil {
		return AdminSnapshot{}, err
	}
	data, nodeErr := adminHTTPGet(ctx, p.client, endpoint+"/nodes")
	var nodes []AdminNode
	if nodeErr == nil {
		nodes, nodeErr = adminSlurmNodes(data)
	}
	return adminSnapshot(jobs, nodes, nodeErr), nil
}

func (p *SlurmRestdProvider) LookupAdminJob(ctx context.Context, id string) (*AdminJob, error) {
	if err := adminValidateSlurmID(id); err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(p.baseURL, "/") + "/slurm/" + p.apiVersion + "/job/" + url.PathEscape(id)
	data, err := adminHTTPGet(ctx, p.client, endpoint)
	if err != nil {
		return nil, err
	}
	jobs, err := adminDecodeSlurmJobs(data)
	if err != nil {
		return nil, err
	}
	return adminUniqueJob(jobs, id)
}

func (p *SlurmCLIProvider) QueryAdmin(ctx context.Context, filter AdminJobFilter) (AdminSnapshot, error) {
	if filter.Active() {
		return AdminSnapshot{}, fmt.Errorf("HepJob ClassAd filters apply only to Condor jobs")
	}
	if strings.TrimSpace(p.cluster) == "" {
		return AdminSnapshot{}, fmt.Errorf("Slurm admin query requires an exact cluster")
	}
	jobs, err := p.adminJobs(ctx, nil)
	if err != nil {
		return AdminSnapshot{}, err
	}
	args := append([]string{"--json", "--all"}, p.squeueArgs()...)
	data, nodeErr := execCommand(ctx, p.squeueEnv(), "sinfo", args...)
	var nodes []AdminNode
	if nodeErr == nil {
		nodes, nodeErr = adminSlurmNodes(data)
	}
	return adminSnapshot(jobs, nodes, nodeErr), nil
}

func (p *SlurmCLIProvider) LookupAdminJob(ctx context.Context, id string) (*AdminJob, error) {
	if strings.TrimSpace(p.cluster) == "" {
		return nil, fmt.Errorf("Slurm admin lookup requires an exact cluster")
	}
	if err := adminValidateSlurmID(id); err != nil {
		return nil, err
	}
	jobs, err := p.adminJobs(ctx, []string{"-j", id})
	if err != nil {
		return nil, err
	}
	return adminUniqueJob(jobs, id)
}

func (p *SlurmCLIProvider) adminJobs(ctx context.Context, filter []string) ([]AdminJob, error) {
	args := append([]string{"--json", "--all"}, filter...)
	args = append(args, p.squeueArgs()...)
	data, err := execCommand(ctx, p.squeueEnv(), "squeue", args...)
	if err != nil {
		return nil, err
	}
	return adminDecodeSlurmJobs(data)
}

func adminValidateSlurmID(id string) error {
	parsed, err := strconv.ParseUint(id, 10, 53)
	if err != nil || parsed == 0 || strconv.FormatUint(parsed, 10) != id {
		return fmt.Errorf("invalid Slurm job ID")
	}
	return nil
}

func adminDecodeSlurmJobs(data []byte) ([]AdminJob, error) {
	raws, err := decodeSlurmJobs(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return adminMapJobs(raws, adminSlurmJob)
}

func adminSlurmNodes(data []byte) ([]AdminNode, error) {
	var body struct {
		Nodes  []map[string]any `json:"nodes"`
		Errors []any            `json:"errors"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, fmt.Errorf("invalid Slurm nodes: %w", err)
	}
	if body.Nodes == nil || len(body.Errors) != 0 {
		return nil, fmt.Errorf("invalid Slurm nodes response")
	}
	nodes := []AdminNode{}
	for _, raw := range body.Nodes {
		names, err := expandAdminHostlist(strValue(raw["name"]))
		if err != nil || len(names) == 0 {
			return nil, fmt.Errorf("invalid Slurm node name")
		}
		state := "unknown"
		unavailable := false
		for _, flag := range adminStateWords(raw["state"]) {
			switch flag {
			case "DOWN", "DRAIN", "DRAINED", "DRAINING", "FAIL", "FAILING", "NO_RESPOND", "MAINT", "POWER_DOWN", "POWERED_DOWN", "POWERING_DOWN", "POWERING_UP":
				unavailable = true
			case "ALLOCATED", "MIXED", "COMPLETING":
				state = "busy"
			case "IDLE":
				if state != "busy" {
					state = "idle"
				}
			}
		}
		if unavailable {
			state = "unavailable"
		}
		for _, name := range names {
			nodes = append(nodes, AdminNode{Name: name, State: state})
		}
	}
	return adminMergeNodes(nodes), nil
}
