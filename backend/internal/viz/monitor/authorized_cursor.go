package monitor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/joblens/tap/internal/viz/jobs"
)

type monitorCursorWindow struct {
	From          string `json:"from"`
	To            string `json:"to"`
	Authorization string `json:"authorization"`
	Request       string `json:"request"`
}

// 绑定身份与实例而非观测时刻；续页另行检查当前授权是否仍包含冻结窗口。
func authorizationFingerprint(scope *jobs.AuthorizedJobScope) string {
	instances := make(map[string]string)
	for tag, bounds := range scope.TagBounds() {
		instances[tag] = bounds.SubmittedAt.UTC().Format(time.RFC3339Nano)
	}
	value := struct {
		Owner     string
		Cluster   string
		Job       string
		Instances map[string]string
	}{scope.Username(), scope.ClusterName(), scope.JobID(), instances}
	encoded, _ := json.Marshal(value)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func requestFingerprint(p Params) string {
	value := struct {
		Start    string
		End      string
		Since    string
		Sections []string
		Interval string
	}{p.RequestedStart, p.RequestedEnd, p.Since, p.Sections, p.Interval}
	encoded, _ := json.Marshal(value)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func authorizedCursorParams(p Params, cursor *monitorCursor) (Params, error) {
	if cursor == nil {
		return p, nil
	}
	window := cursor.Window
	// 旧 v1 游标没有可证明的身份和窗口，只能要求刷新，不能推测补全授权。
	if window == nil || window.Authorization != authorizationFingerprint(p.Authorization) || window.Request != requestFingerprint(p) {
		return Params{}, errors.New("cursor authorization changed")
	}
	from, to, err := p.Authorization.ClampWindow(window.From, window.To)
	if err != nil || from != window.From || to != window.To {
		return Params{}, errors.New("cursor window outside current authorization")
	}
	bounded := p
	bounded.StartTime, bounded.EndTime = from, to
	return bounded, nil
}
