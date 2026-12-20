package scheduler

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// AdminJobFilter 只筛选 Condor ClassAd 属性，不参与作业身份和 tag 路由。
type AdminJobFilter struct {
	JobType   string `json:"hepjob_job_type"`
	RealGroup string `json:"hepjob_real_group"`
}

func (f AdminJobFilter) Active() bool { return f.JobType != "" || f.RealGroup != "" }

// Validate 限制输入长度和控制字符；引号及反斜杠作为普通字符串处理。
func (f AdminJobFilter) Validate() error {
	for _, field := range []struct{ name, value string }{{"HepJob_JobType", f.JobType}, {"HepJob_RealGroup", f.RealGroup}} {
		if len(field.value) > 256 || !utf8.ValidString(field.value) || strings.IndexFunc(field.value, unicode.IsControl) >= 0 {
			return fmt.Errorf("%s must be a UTF-8 string of at most 256 bytes without control characters", field.name)
		}
	}
	return nil
}

func (f AdminJobFilter) Matches(job AdminJob) bool {
	return (f.JobType == "" || job.HepJobType == f.JobType) && (f.RealGroup == "" || job.HepRealGroup == f.RealGroup)
}

func (f AdminJobFilter) condorConstraint() (string, error) {
	if err := f.Validate(); err != nil {
		return "", err
	}
	conditions := []string{}
	for _, field := range []struct{ name, value string }{{"HepJob_JobType", f.JobType}, {"HepJob_RealGroup", f.RealGroup}} {
		if field.value != "" {
			quoted := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(field.value) + `"`
			// strcmp 使调度端与 Go 的大小写敏感精确匹配保持一致。
			conditions = append(conditions, fmt.Sprintf("strcmp(%s, %s) == 0", field.name, quoted))
		}
	}
	if len(conditions) == 0 {
		return "true", nil
	}
	return strings.Join(conditions, " && "), nil
}

func filterAdminSnapshot(snapshot AdminSnapshot, filter AdminJobFilter) AdminSnapshot {
	if !filter.Active() {
		return snapshot
	}
	filtered := make([]AdminJob, 0, len(snapshot.Jobs))
	for _, job := range snapshot.Jobs {
		if filter.Matches(job) {
			filtered = append(filtered, job)
		}
	}
	// 保留过滤前的来源完整性，避免缩小列表掩盖上游截断。
	snapshot.Jobs = filtered
	return snapshot
}
