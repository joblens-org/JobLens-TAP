package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestAdminCondorFiltersClassAdsBeforeLimitAndKeepsFieldValues(t *testing.T) {
	t.Setenv("JOBLENS_ADMIN_CONDOR_RESULT_LIMIT", "2")
	filter := AdminJobFilter{JobType: "simulation", RealGroup: "juno"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		query := r.URL.Query()
		if query.Get("constraint") != `strcmp(HepJob_JobType, "simulation") == 0 && strcmp(HepJob_RealGroup, "juno") == 0` {
			t.Errorf("filter was not sent to Condor: %s", query.Get("constraint"))
		}
		for _, attr := range []string{"HepJob_JobType", "HepJob_RealGroup"} {
			if !strings.Contains(query.Get("projection"), attr) {
				t.Errorf("missing projection %s", attr)
			}
		}
		// 上游返回不匹配项时仍须过滤，并保留原始结果达到上限的证据。
		_, _ = w.Write([]byte(`[{"classad":{"ClusterId":7,"ProcId":0,"Owner":"alice","Qdate":1700000000,"JobStatus":2,"HepJob_JobType":"simulation","HepJob_RealGroup":"juno"}},{"classad":{"clusterid":8,"procid":0,"owner":"bob","qdate":1700000000,"jobstatus":2,"hepjob_jobtype":"simulation","hepjob_realgroup":"other"}}]`))
	}))
	defer server.Close()
	result, err := NewCondorRestdProvider(server.URL, "schedd-a", server.Client()).WithPool("pool-a").QueryAdmin(context.Background(), filter)
	if err != nil || len(result.Jobs) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if result.Jobs[0].JobID != "7.0" || result.Jobs[0].HepJobType != "simulation" || result.Jobs[0].HepRealGroup != "juno" {
		t.Fatalf("ClassAd mapping=%+v", result.Jobs[0])
	}
	if result.Complete || result.Status != "partial" {
		t.Fatalf("filter hid upstream truncation: %+v", result)
	}
}

func TestAdminCondorCLIFilterEscapesLiteralsAndDoesNotChangeLookup(t *testing.T) {
	filter := AdminJobFilter{JobType: `sim\" || true || "`, RealGroup: "juno"}
	previous := execCommand
	t.Cleanup(func() { execCommand = previous })
	lookup := false
	execCommand = func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
		if name == "condor_status" {
			return []byte(`[]`), nil
		}
		want := `strcmp(HepJob_JobType, "sim\\\" || true || \"") == 0 && strcmp(HepJob_RealGroup, "juno") == 0`
		if lookup {
			want = "ClusterId==7 && ProcId==0"
		}
		found := false
		for i, arg := range args {
			if arg == "-constraint" && i+1 < len(args) {
				found = true
				if args[i+1] != want {
					t.Errorf("constraint=%q want=%q", args[i+1], want)
				}
			}
		}
		if !found {
			t.Error("CLI query omitted constraint")
		}
		return json.Marshal([]map[string]any{{"ClusterId": 7, "ProcId": 0, "Owner": "alice", "Qdate": 1700000000, "JobStatus": 2, "HepJob_JobType": filter.JobType, "HepJob_RealGroup": filter.RealGroup}})
	}
	p := NewCondorCLIProvider().WithSchedd("schedd-a").WithPool("pool-a")
	result, err := p.QueryAdmin(context.Background(), filter)
	if err != nil || len(result.Jobs) != 1 || result.Jobs[0].HepJobType != filter.JobType {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	lookup = true
	if _, err := p.LookupAdminJob(context.Background(), "7.0"); err != nil {
		t.Fatal(err)
	}
}

func TestAdminClassAdFilterCombinesExactFieldsAndExcludesMissingValues(t *testing.T) {
	list := []AdminJob{
		{JobID: "1", HepJobType: "sim", HepRealGroup: "juno"},
		{JobID: "2", HepJobType: "sim", HepRealGroup: "other"},
		{JobID: "3", HepJobType: "Sim", HepRealGroup: "juno"},
		{JobID: "4"},
	}
	for _, tc := range []struct {
		filter AdminJobFilter
		want   []string
	}{
		{AdminJobFilter{}, []string{"1", "2", "3", "4"}},
		{AdminJobFilter{JobType: "sim"}, []string{"1", "2"}},
		{AdminJobFilter{RealGroup: "juno"}, []string{"1", "3"}},
		{AdminJobFilter{JobType: "sim", RealGroup: "juno"}, []string{"1"}},
	} {
		var got []string
		for _, job := range list {
			if tc.filter.Matches(job) {
				got = append(got, job.JobID)
			}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("filter=%+v got=%v want=%v", tc.filter, got, tc.want)
		}
	}
}
