package scheduler

import "math"

// CondorAttempt 来自调度器或受信 starter，初次执行的 Starts 可以为零。
// 四项缺一时整个见证无效，不能用排队时间或首次启动日期替代。
type CondorAttempt struct {
	GlobalID   string
	Starts     int64
	StartedAt  int64
	RemoteHost string
}

func AttemptFromFields(id, starts, date, host any) CondorAttempt {
	n, nok := starts.(float64)
	t, tok := date.(float64)
	gid, _ := id.(string)
	slot, _ := host.(string)
	if !nok || !tok || n < 0 || n > math.MaxInt32 || t <= 0 || t > 1<<53 || math.Trunc(n) != n || math.Trunc(t) != t || gid == "" || slot == "" {
		return CondorAttempt{}
	}
	return CondorAttempt{gid, int64(n), int64(t), slot}
}
