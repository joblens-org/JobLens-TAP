package scheduler

import "testing"

func TestProfileAttemptEvidence(t *testing.T) {
	ad := map[string]any{"globaljobid": "s#525.0#100", "jobcurrentstartdate": float64(101), "remotehost": "slot1@node"}
	if mapCondorClassad(ad, "s").Attempt.GlobalID != "" {
		t.Fatal("missing start count became zero")
	}
	ad["numjobstarts"] = float64(0)
	j := mapCondorClassad(ad, "s")
	if j.Attempt.GlobalID != "s#525.0#100" || j.Attempt.Starts != 0 || j.Attempt.StartedAt != 101 || j.Attempt.RemoteHost != "slot1@node" {
		t.Fatal("first attempt not retained")
	}
	delete(ad, "jobcurrentstartdate")
	ad["jobstartdate"] = float64(101)
	if mapCondorClassad(ad, "s").Attempt.GlobalID != "" {
		t.Fatal("JobStartDate substituted")
	}
}
