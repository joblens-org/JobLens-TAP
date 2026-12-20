package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestProfileNodeRequiresUniqueHealthyService(t *testing.T) {
	const ok = `{"host":"worker.example","status":"healthy","base_url":"http://worker.example:7592","port":7592}`
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{"[" + ok + "]", true},
		{"[]", false},
		{"[" + ok + "," + ok + "]", false},
		{`[{"host":"worker.example","status":"unknown","base_url":"http://worker.example:7592","port":7592}]`, false},
		{`[{"host":"worker.example","status":"healthy","base_url":"http://other:7592","port":7592}]`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/registry/services/by-host/worker.example" || r.Header.Get("Authorization") != "" || r.Header.Get(AgentTokenHeader) != "" {
				t.Error("unexpected registry request")
			}
			fmt.Fprint(w, tc.body)
		}))
		c := NewServiceRegistryClient(srv.URL+"/registry/", time.Second)
		got, err := c.ProfileNodeURL(context.Background(), "slot1_1@worker.example")
		srv.Close()
		if tc.valid != (err == nil) || tc.valid && got != "http://worker.example:7592" {
			t.Fatalf("%s: %q %v", tc.body, got, err)
		}
	}
}
