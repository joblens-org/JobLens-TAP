package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/joblens/tap/internal/cluster"
	"github.com/joblens/tap/internal/config"
	"github.com/joblens/tap/internal/repository"
	"github.com/joblens/tap/internal/service"
	"github.com/joblens/tap/internal/viz/jobs"
)

const (
	samplePageSize               = 200
	sampleMaxPages               = 50
	sampleMaxJobs                = 1000
	sampleMaxResponseBytes int64 = 8 << 20
	sampleWindow                 = 15 * time.Minute
)

type sampleIdentity struct {
	job  jobs.AdminJob
	from time.Time
}

// NewSampleReader 按当前调度身份读取近十五分钟最新帧；到达资源上限时明确返回不完整错误。
func NewSampleReader(cfg *config.Config, clients *repository.ClientManager, clusters *cluster.Manager) func(context.Context, string, []jobs.AdminJob, time.Time) ([]Sample, error) {
	return func(ctx context.Context, clusterName string, current []jobs.AdminJob, now time.Time) ([]Sample, error) {
		out := []Sample{}
		if len(current) == 0 {
			return out, nil
		}
		if clients == nil || clusters == nil {
			return out, fmt.Errorf("管理员采样 ES 依赖未配置")
		}
		if len(current) > sampleMaxJobs {
			return out, fmt.Errorf("管理员采样作业上限 %d 已超出，覆盖不完整", sampleMaxJobs)
		}
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		scoped := make(map[string]sampleIdentity, len(current))
		alternatives := make([]any, 0, len(current))
		for _, job := range current {
			submitted, err := parseTime(job.SubmittedAt)
			if err != nil || submitted.After(now) || job.ClusterName != clusterName || job.Tag == "" || job.JobID == "" {
				return out, fmt.Errorf("管理员采样作业身份无效")
			}
			from := now.Add(-sampleWindow)
			if submitted.After(from) {
				from = submitted
			}
			key := identity(job.Tag, job.JobID)
			if _, exists := scoped[key]; exists {
				return out, fmt.Errorf("管理员采样作业身份重复")
			}
			scoped[key] = sampleIdentity{job: job, from: from}
			filters := []any{sampleTerm("job_info.clusterTag.keyword", job.Tag), service.NativeJobIDFilterClause(job.JobID), sampleRange(from, now)}
			if job.Owner != "" {
				field := "job_info.sub_attr.owner"
				if strings.EqualFold(job.ClusterType, "slurm") {
					field = "job_info.sub_attr.user"
				}
				// 旧采样未写入属主时仍可读；已写入的属主必须匹配当前调度证据。
				missingOwner := map[string]any{"bool": map[string]any{"must_not": []any{map[string]any{"exists": map[string]any{"field": field}}}}}
				ownerMatch := map[string]any{"bool": map[string]any{"minimum_should_match": 1, "should": []any{sampleTerm(field+".keyword", job.Owner), missingOwner}}}
				filters = append(filters, ownerMatch)
			}
			alternatives = append(alternatives, map[string]any{"bool": map[string]any{"filter": filters}})
		}
		client, meta, err := clients.GetClientForCluster(clusterName)
		if err != nil {
			return out, err
		}
		for _, collector := range Collectors {
			index := collector + "_collector_*"
			if cfg != nil && cfg.Registry != nil {
				index = cfg.Registry.RenderIndexName(collector, "*")
			}
			var after map[string]any
			cursors := map[string]bool{}
			bucketsSeen := map[string]bool{}
			for page := 0; page < sampleMaxPages; page++ {
				if err := ctx.Err(); err != nil {
					return out, err
				}
				query := sampleQuery(meta.Name, collector, alternatives, after)
				// 带响应字节预算的 Search 同时拒绝 timed_out 和失败分片。
				result, err := client.Search(ctx, []string{index}, query, "", sampleMaxResponseBytes)
				if err != nil {
					return out, fmt.Errorf("管理员采样 %s: %w", collector, err)
				}
				samples, next, err := parseSamplePage(result, clusterName, meta.Name, collector, scoped, now)
				if err != nil {
					return out, fmt.Errorf("管理员采样 %s: %w", collector, err)
				}
				for _, sample := range samples {
					key := identity(sample.Tag, sample.JobID, sample.Host, sample.Step)
					if bucketsSeen[key] {
						return out, fmt.Errorf("管理员采样 %s 重复分桶，覆盖不完整", collector)
					}
					bucketsSeen[key] = true
				}
				out = append(out, samples...)
				if len(next) == 0 {
					break
				}
				encoded, _ := json.Marshal(next)
				if cursors[string(encoded)] {
					return out, fmt.Errorf("管理员采样 %s 分页游标未推进", collector)
				}
				cursors[string(encoded)] = true
				after = next
				if page == sampleMaxPages-1 {
					return out, fmt.Errorf("管理员采样 %s 达到 %d 页上限，覆盖不完整", collector, sampleMaxPages)
				}
			}
		}
		return out, nil
	}
}

func sampleTerm(field string, value any) map[string]any {
	return map[string]any{"term": map[string]any{field: value}}
}
func sampleRange(from, to time.Time) map[string]any {
	return map[string]any{"range": map[string]any{"@timestamp": map[string]any{"gte": from.UTC().Format(time.RFC3339Nano), "lte": to.UTC().Format(time.RFC3339Nano)}}}
}

func sampleQuery(clusterName, collector string, alternatives []any, after map[string]any) map[string]any {
	sources := []any{}
	for _, field := range [][2]string{{"tag", "job_info.clusterTag.keyword"}, {"job", "job_info.JobNativeID.keyword"}, {"host", "hostname.keyword"}, {"step", "job_info.sub_attr.step_id"}} {
		sources = append(sources, map[string]any{field[0]: map[string]any{"terms": map[string]any{"field": field[1], "missing_bucket": true}}})
	}
	composite := map[string]any{"size": samplePageSize, "sources": sources}
	if len(after) > 0 {
		composite["after"] = after
	}
	fields := []string{"@timestamp", "hostname", "job_info.cluster_name", "job_info.clusterName", "job_info.clusterTag", "job_info.NativeJobID", "job_info.JobNativeID", "job_info.sub_attr.owner", "job_info.sub_attr.user", "job_info.sub_attr.step_id", "data.collect_period"}
	switch collector {
	case "cpumem":
		fields = append(fields, "data.summary.cpuPercent", "data.summary.mem_rss_kb", "data.process_data.cpuPercent", "data.process_data.mem_rss_kb", "data.processes.cpuPercent", "data.processes.mem_rss_kb")
	case "new_io_usage":
		fields = append(fields, "data.job_total.rchar_speed", "data.job_total.wchar_speed")
	}
	return map[string]any{
		"size": 0, "timeout": "5s", "track_total_hits": false,
		"query": map[string]any{"bool": map[string]any{"filter": []any{service.ClusterNameFilterClause(clusterName), map[string]any{"bool": map[string]any{"should": alternatives, "minimum_should_match": 1}}}}},
		"aggs":  map[string]any{"instances": map[string]any{"composite": composite, "aggs": map[string]any{"latest": map[string]any{"top_hits": map[string]any{"size": 1, "sort": []any{map[string]any{"@timestamp": "desc"}}, "_source": map[string]any{"includes": fields}}}}}},
	}
}

func parseSamplePage(result *repository.SearchResult, clusterName, realName, collector string, current map[string]sampleIdentity, now time.Time) ([]Sample, map[string]any, error) {
	invalid := func() ([]Sample, map[string]any, error) {
		return nil, nil, fmt.Errorf("ES 采样响应无效或不属于当前作业窗口")
	}
	if result == nil || result.TimedOut {
		return invalid()
	}
	agg := object(result.Aggregations["instances"])
	buckets, ok := agg["buckets"].([]any)
	if !ok || len(buckets) > samplePageSize {
		return invalid()
	}
	var next map[string]any
	if value, exists := agg["after_key"]; exists {
		next, ok = value.(map[string]any)
		if !ok || len(next) != 4 || len(buckets) == 0 {
			return invalid()
		}
		for _, key := range []string{"tag", "job", "host", "step"} {
			if _, ok := next[key]; !ok {
				return invalid()
			}
		}
	}
	if len(buckets) == samplePageSize && len(next) == 0 {
		return invalid()
	}
	out := make([]Sample, 0, len(buckets))
	for _, value := range buckets {
		bucket := object(value)
		count := positive(bucket["doc_count"])
		if count == nil || *count < 1 || *count != math.Trunc(*count) {
			return invalid()
		}
		key := object(bucket["key"])
		if len(key) != 4 {
			return invalid()
		}
		hits := list(object(object(bucket["latest"])["hits"])["hits"])
		if len(hits) != 1 {
			return invalid()
		}
		source := object(object(hits[0])["_source"])
		info := object(source["job_info"])
		attr := object(info["sub_attr"])
		tag, _ := key["tag"].(string)
		jobID, _ := key["job"].(string)
		host, _ := key["host"].(string)
		step, ok := sampleStep(key["step"])
		if !ok {
			return invalid()
		}
		sourceStep, ok := sampleStep(attr["step_id"])
		if !ok || step != sourceStep {
			return invalid()
		}
		timestamp, _ := source["@timestamp"].(string)
		at, err := parseTime(timestamp)
		scope, exists := current[identity(tag, jobID)]
		if !exists || host == "" || source["hostname"] != host || info["cluster_name"] != realName || info["clusterTag"] != tag || info["NativeJobID"] != jobID || err != nil || at.Before(scope.from) || at.After(now) {
			return invalid()
		}
		ownerField := "owner"
		if strings.EqualFold(scope.job.ClusterType, "slurm") {
			ownerField = "user"
		}
		owner, ownerOK := attr[ownerField].(string)
		if attr[ownerField] != nil && (!ownerOK || (scope.job.Owner != "" && owner != scope.job.Owner)) {
			return invalid()
		}
		data := object(source["data"])
		sample := Sample{ClusterName: clusterName, Tag: tag, JobID: jobID, Host: host, Step: step, Collector: collector, Owner: owner, At: at, Metrics: metricsFromSample(collector, data)}
		if period := positive(data["collect_period"]); period != nil {
			if ms := positive(*period * 1000); ms != nil {
				sample.PeriodMS = *ms
			}
		}
		out = append(out, sample)
	}
	return out, next, nil
}

func sampleStep(value any) (string, bool) {
	switch v := value.(type) {
	case nil:
		return "", true
	case string:
		return v, true
	case float64:
		if v >= 0 && v == math.Trunc(v) && !math.IsInf(v, 0) {
			return strconv.FormatFloat(v, 'f', -1, 64), true
		}
	}
	return "", false
}

// metricsFromSample 仅解释同一帧内的可聚合速率和瞬时值，不把缺失字段补零。
func metricsFromSample(collector string, data map[string]any) Metrics {
	if collector == "new_io_usage" {
		total := object(data["job_total"])
		read, write := positive(total["rchar_speed"]), positive(total["wchar_speed"])
		if read == nil || write == nil {
			return Metrics{}
		}
		return Metrics{IOBytesPerSecond: positive(*read + *write)}
	}
	if collector != "cpumem" {
		return Metrics{}
	}
	summary := object(data["summary"])
	cpu, rss := positive(summary["cpuPercent"]), positive(summary["mem_rss_kb"])
	processes := list(data["process_data"])
	if len(processes) == 0 {
		processes = list(data["processes"])
	}
	if cpu == nil {
		cpu = sumSampleProcesses(processes, "cpuPercent")
	}
	if rss == nil {
		rss = sumSampleProcesses(processes, "mem_rss_kb")
	}
	metrics := Metrics{}
	if cpu != nil {
		metrics.CPUCores = positive(*cpu / 100)
	}
	if rss != nil {
		metrics.RSSBytes = positive(*rss * 1024)
	}
	return metrics
}

func sumSampleProcesses(processes []any, field string) *float64 {
	if len(processes) == 0 {
		return nil
	}
	var total float64
	for _, item := range processes {
		value := positive(object(item)[field])
		if value == nil {
			return nil
		}
		total += *value
	}
	return positive(total)
}
func object(value any) map[string]any { result, _ := value.(map[string]any); return result }
func list(value any) []any            { result, _ := value.([]any); return result }
func positive(value any) *float64 {
	var number float64
	switch v := value.(type) {
	case float64:
		number = v
	case int:
		number = float64(v)
	case int64:
		number = float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return nil
		}
		number = parsed
	default:
		return nil
	}
	if number < 0 || math.IsNaN(number) || math.IsInf(number, 0) {
		return nil
	}
	return &number
}
