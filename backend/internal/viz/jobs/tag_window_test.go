package jobs

import (
	"testing"
	"time"
)

func TestTagWindowsPreserveDisjointLifetimes(t *testing.T) {
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	scope := &AuthorizedJobScope{cluster: ResolvedCluster{Name: "c"}, tags: []string{"a", "b"}, bounds: map[string]JobTimeBounds{
		"a": {SubmittedAt: first, VerifiedUntil: first.Add(time.Hour)},
		"b": {SubmittedAt: first.Add(3 * time.Hour), VerifiedUntil: first.Add(4 * time.Hour)},
	}}
	windows, err := scope.TagWindows("", "")
	if err != nil || len(windows) != 2 {
		t.Fatalf("windows=%v err=%v", windows, err)
	}
	if windows[0].To != first.Add(time.Hour).Format(time.RFC3339) || windows[1].From != first.Add(3*time.Hour).Format(time.RFC3339) {
		t.Fatal("逐 tag 生命周期被扩张")
	}
	if _, err := scope.TagWindows(first.Add(2*time.Hour).Format(time.RFC3339), first.Add(150*time.Minute).Format(time.RFC3339)); err == nil {
		t.Fatal("生命周期空隙获授权")
	}
}
