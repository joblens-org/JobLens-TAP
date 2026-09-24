// Package records 监控历史记录编排服务。
//
// 移植权威：legacy/backend/services/record_service.py（幂等添加、是否已记录、
// 用户记录列表），底层复用 Phase 1 的 internal/store（job_monitor_records 表，
// 与 Python backend/db/monitor_db.py 双向互操作）。
//
// 语义对齐要点：
//   - AddRecord ↔ add_monitor_record：归属取 tgt_username（仅 admin 且非空），
//     幂等判定按「归属 + jobId + cluster_name + user_groups」；命中已存在返回
//     Created=false（不产生新行）。
//   - IsJobRecorded ↔ is_job_recorded：按 owner 过滤，防跨用户枚举。
//   - GetUserRecords ↔ get_user_records：admin 可代查 tgt_username；user_groups
//     非空时按组过滤；monitorStartTime 倒序（由 store 保证）。
//   - FindRecord ↔ db.get_record_by_username_and_job_id：供 job_is_exist 的
//     「作业已停止但有记录」分支兜底。
//
// 可空列（cluster_name/nodeIp/startTime/monitorStartTime/created_at/user_groups）
// 序列化为 JSON null 或字符串，逐键对齐 Python SELECT * 行转 dict 的形态。
package records

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/joblens/tap/internal/store"
)

// Service 监控记录服务：持有元数据库 store。
type Service struct {
	store *store.Store
}

// NewService 构造记录服务。st 为 nil 时各方法返回错误（装配方负责提供）。
func NewService(st *store.Store) *Service {
	return &Service{store: st}
}

// AddParams 对齐 add_monitor_record 的关键字参数。
type AddParams struct {
	// Username 会话用户名（非 admin 时的归属）。
	Username string
	// IsAdmin 是否管理员（决定是否采用 TgtUsername 作为归属）。
	IsAdmin bool
	// JobInfo 作业信息 dict，至少含 jobId/owner/startTime/monitorStartTime；
	// nodeIp 缺省补空串（Slurm PENDING 无节点信息）。
	JobInfo map[string]any
	// TgtUsername 目标用户名；仅 IsAdmin 且非空时作为归属。
	TgtUsername string
	// ClusterName 集群名（写入记录并参与幂等判定）。
	ClusterName string
	// UserGroupsList 用户组列表；空列表写空串并跳过组过滤。
	UserGroupsList []string
}

// AddResult 对齐 add_monitor_record 的返回值：{"created": bool, "record_id"?: int}。
type AddResult struct {
	// Created 本次是否新建记录（false 表示幂等命中）。
	Created bool
	// RecordID 新建记录的 id（Created=false 时为 0）。
	RecordID int64
}

// AddRecord 幂等添加监控记录，对照 add_monitor_record：
// 已存在（归属 + jobId + cluster_name + user_groups）返回 Created=false，
// 否则新增并返回 Created=true 与 record_id。
func (s *Service) AddRecord(ctx context.Context, p AddParams) (AddResult, error) {
	if s.store == nil {
		return AddResult{}, errors.New("record store unavailable")
	}
	// job_info["jobId"] 缺失在 Python 中触发 KeyError；此处直接报错由端点映射 500。
	jobIDValue, ok := p.JobInfo["jobId"]
	if !ok {
		return AddResult{}, errors.New("'jobId'")
	}
	jobID := scalarString(jobIDValue)

	// 归属：仅 admin 且 tgt_username 非空时取 tgt，否则取会话用户名。
	owner := p.Username
	if p.IsAdmin && p.TgtUsername != "" {
		owner = p.TgtUsername
	}
	groupsStr := joinGroups(p.UserGroupsList)

	existing, err := s.store.GetRecordByJobID(ctx, jobID, store.RecordQuery{
		Owner:       owner,
		ClusterName: &p.ClusterName,
		UserGroups:  groupsStr,
	})
	if err != nil {
		return AddResult{}, err
	}
	if existing != nil {
		// 已记录：幂等返回，不重复写入。
		return AddResult{Created: false}, nil
	}

	// 对照 record_service：补写 cluster_name / user_groups，nodeIp 缺省为空串。
	// （Python 会原地修改 job_info，此处保持同样的可观察语义。）
	p.JobInfo["cluster_name"] = p.ClusterName
	if groupsStr != nil {
		p.JobInfo["user_groups"] = *groupsStr
	} else {
		p.JobInfo["user_groups"] = ""
	}
	if _, ok := p.JobInfo["nodeIp"]; !ok {
		p.JobInfo["nodeIp"] = ""
	}

	record, err := buildRecord(p.JobInfo, p.ClusterName)
	if err != nil {
		return AddResult{}, err
	}
	// store.AddRecord 自带 owner+jobId+cluster_name 级幂等（T1 设计），作为
	// 服务级判定之外的兜底；user_groups 不同时服务级判定会放行，而 store 不会
	// 重复插入（放弃 Python「同 owner/job/cluster 不同组会再插一行」的边缘行为）。
	record.Owner = owner
	recordID, err := s.store.AddRecord(ctx, record)
	if err != nil {
		return AddResult{}, err
	}
	return AddResult{Created: true, RecordID: recordID}, nil
}

// IsJobRecorded 对照 is_job_recorded：按 owner 过滤判断作业是否已有监控记录，
// 防止跨用户枚举。userGroups 为 nil 时不过滤（空指针 = Python None）。
func (s *Service) IsJobRecorded(ctx context.Context, username, jobID, clusterName string, userGroups *string) (bool, error) {
	record, err := s.FindRecord(ctx, username, jobID, clusterName, userGroups)
	if err != nil {
		return false, err
	}
	return record != nil, nil
}

// FindRecord 对照 db.get_record_by_username_and_job_id：按 owner + jobId 查询，
// 可选按 cluster_name / user_groups 过滤，返回序列化后的记录 dict 或 nil。
func (s *Service) FindRecord(ctx context.Context, owner, jobID, clusterName string, userGroups *string) (map[string]any, error) {
	if s.store == nil {
		return nil, errors.New("record store unavailable")
	}
	record, err := s.store.GetRecordByJobID(ctx, jobID, store.RecordQuery{
		Owner:       owner,
		ClusterName: &clusterName,
		UserGroups:  userGroups,
	})
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, nil
	}
	return RecordToMap(*record), nil
}

// GetUserRecords 对照 get_user_records：admin 可代查 tgt_username；userGroups 非空
// 时按组过滤；返回记录列表（monitorStartTime 倒序，由 store 保证）。
func (s *Service) GetUserRecords(ctx context.Context, username string, isAdmin bool, tgtUsername string, userGroups *string) ([]map[string]any, error) {
	if s.store == nil {
		return nil, errors.New("record store unavailable")
	}
	queryUser := username
	if isAdmin && tgtUsername != "" {
		queryUser = tgtUsername
	}
	records, err := s.store.GetUserRecords(ctx, queryUser)
	if err != nil {
		return nil, err
	}
	// store.GetUserRecords 未提供 user_groups 过滤（与 Python 的 limit 参数同样
	// 未落到 SQL 不同，Python 的 user_groups 过滤是实际生效的），故在服务层补齐。
	result := make([]map[string]any, 0, len(records))
	for _, record := range records {
		if userGroups != nil && (!record.UserGroups.Valid || record.UserGroups.String != *userGroups) {
			continue
		}
		result = append(result, RecordToMap(record))
	}
	return result, nil
}

// RecordToMap 把 store.Record 序列化为逐键对齐 Python dict(row) 的 map：
// 可空列（sql.NullString 无效）落为 nil（JSON null），其余为字符串。
func RecordToMap(record store.Record) map[string]any {
	return map[string]any{
		"id":               record.ID,
		"owner":            record.Owner,
		"jobId":            record.JobID,
		"cluster_name":     nullableString(record.ClusterName),
		"nodeIp":           nullableString(record.NodeIP),
		"startTime":        nullableString(record.StartTime),
		"monitorStartTime": nullableString(record.MonitorStartTime),
		"created_at":       nullableString(record.CreatedAt),
		"user_groups":      nullableString(record.UserGroups),
		"note":             record.Note,
		"archived":         record.Archived,
	}
}

// buildRecord 从已补全的 job_info 构造 store.Record，并镜像 Python add_record 的
// 必填字段校验（owner/startTime/monitorStartTime；nodeIp 已由 AddRecord 补全）。
func buildRecord(jobInfo map[string]any, clusterName string) (store.Record, error) {
	owner, err := requiredString(jobInfo, "owner")
	if err != nil {
		return store.Record{}, err
	}
	if _, err := requiredValue(jobInfo, "startTime"); err != nil {
		return store.Record{}, err
	}
	if _, err := requiredValue(jobInfo, "monitorStartTime"); err != nil {
		return store.Record{}, err
	}
	return store.Record{
		Owner:            owner,
		JobID:            scalarString(jobInfo["jobId"]),
		ClusterName:      sql.NullString{String: clusterName, Valid: true},
		NodeIP:           nullableStringFromValue(jobInfo["nodeIp"]),
		StartTime:        nullableStringFromValue(jobInfo["startTime"]),
		MonitorStartTime: nullableStringFromValue(jobInfo["monitorStartTime"]),
		UserGroups:       nullableStringFromValue(jobInfo["user_groups"]),
	}, nil
}

// requiredValue 对照 Python 的 `field not in record` 校验：键必须存在。
func requiredValue(jobInfo map[string]any, field string) (any, error) {
	value, ok := jobInfo[field]
	if !ok {
		return nil, fmt.Errorf("缺少必填字段: %s", field)
	}
	return value, nil
}

// requiredString 取必填字符串字段；非字符串标量按 Python str() 归一。
func requiredString(jobInfo map[string]any, field string) (string, error) {
	value, err := requiredValue(jobInfo, field)
	if err != nil {
		return "", err
	}
	if value == nil {
		// Python 允许键存在值为 None，但 owner 列为 NOT NULL，插入会失败；
		// 此处提前报错，端点仍映射为 500，与基线行为等价。
		return "", fmt.Errorf("缺少必填字段: %s", field)
	}
	return scalarString(value), nil
}

// joinGroups 对照 record_service：非空列表用逗号拼接，空列表返回 nil（跳过过滤）。
func joinGroups(groups []string) *string {
	if len(groups) == 0 {
		return nil
	}
	joined := strings.Join(groups, ",")
	return &joined
}

// nullableString 把 sql.NullString 转为 any：无效 → nil，有效 → 字符串。
func nullableString(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

// nullableStringFromValue 把 job_info 中的任意值转为 sql.NullString：
// nil → 无效（SQL NULL），字符串/标量 → 有效字符串。
func nullableStringFromValue(value any) sql.NullString {
	if value == nil {
		return sql.NullString{}
	}
	if text, ok := value.(string); ok {
		return sql.NullString{String: text, Valid: true}
	}
	return sql.NullString{String: scalarString(value), Valid: true}
}

// scalarString 复刻 Python str() 对 JSON 标量的常见形态（bool 首字母大写、
// 整值 float 保留 ".0"），用于 jobId 等字段的字符串化。
func scalarString(value any) string {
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
		if !math.IsInf(v, 0) && !math.IsNaN(v) && v == math.Trunc(v) {
			return strconv.FormatFloat(v, 'f', 1, 64)
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}
