package main

import "testing"

func TestMultiFlagSetOnZeroValue(t *testing.T) {
	var m multiFlag
	if err := m.Set("cluster_tags=scheduler@schedd06.ihep.ac.cn"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := m["cluster_tags"]; got != "scheduler@schedd06.ihep.ac.cn" {
		t.Fatalf("cluster_tags=%q", got)
	}
	if err := m.Set("job=73992885.0"); err != nil {
		t.Fatalf("Set 2: %v", err)
	}
	if len(m) != 2 {
		t.Fatalf("len=%d, want 2", len(m))
	}
	if s := m.String(); s == "" {
		t.Fatal("String() 不应为空")
	}
}

func TestMultiFlagSetInvalid(t *testing.T) {
	var m multiFlag
	for _, bad := range []string{"", "noequals", "=emptykey"} {
		if err := m.Set(bad); err == nil {
			t.Errorf("Set(%q) 应当报错", bad)
		}
	}
	if m != nil {
		t.Errorf("非法输入不应初始化 map, got %v", m)
	}
	if s := m.String(); s != "" {
		t.Errorf("零值 String()=%q, want empty", s)
	}
}
