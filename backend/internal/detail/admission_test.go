package detail

import (
	"errors"
	"testing"

	"github.com/joblens/tap/internal/service"
)

func assertAdmissionRejected(t *testing.T, err error) {
	t.Helper()
	var qe *service.QueryError
	if !errors.As(err, &qe) || qe.Status != service.StatusTooManyRequests || qe.Kind != "AdmissionError" {
		t.Fatalf("err=%v, want 429 AdmissionError", err)
	}
}

func TestAdmissionTotalAndSubjectLimits(t *testing.T) {
	a := NewAdmission(AdmissionLimits{Total: 3, Agent: 8, Subject: 2, Cluster: 10})
	u1 := QueryIdentity{Subject: "u1", Cluster: "c1", Lane: LaneDetail}

	if err := a.Enter(u1); err != nil {
		t.Fatalf("enter 1: %v", err)
	}
	if err := a.Enter(u1); err != nil {
		t.Fatalf("enter 2: %v", err)
	}
	assertAdmissionRejected(t, a.Enter(u1))

	u2 := QueryIdentity{Subject: "u2", Cluster: "c1", Lane: LaneDetail}
	if err := a.Enter(u2); err != nil {
		t.Fatalf("u2 should enter (subject isolated): %v", err)
	}
	assertAdmissionRejected(t, a.Enter(u2))

	a.Leave(u1)
	if err := a.Enter(u2); err != nil {
		t.Fatalf("after leave: %v", err)
	}
}

func TestAdmissionClusterLimit(t *testing.T) {
	a := NewAdmission(AdmissionLimits{Total: 8, Agent: 8, Subject: 8, Cluster: 1})
	c1 := QueryIdentity{Subject: "u1", Cluster: "c1", Lane: LaneDetail}
	if err := a.Enter(c1); err != nil {
		t.Fatalf("enter c1: %v", err)
	}
	assertAdmissionRejected(t, a.Enter(QueryIdentity{Subject: "u2", Cluster: "c1", Lane: LaneDetail}))
	if err := a.Enter(QueryIdentity{Subject: "u2", Cluster: "c2", Lane: LaneDetail}); err != nil {
		t.Fatalf("other cluster should enter: %v", err)
	}
}

func TestAdmissionAgentLaneReservesMargin(t *testing.T) {
	a := NewAdmission(AdmissionLimits{Total: 8, Agent: 8, Subject: 2, Cluster: 10})
	agentID := QueryIdentity{Subject: "u1", Cluster: "c1", Lane: LaneAgent}
	detailID := QueryIdentity{Subject: "u1", Cluster: "c1", Lane: LaneDetail}

	if err := a.Enter(agentID); err != nil {
		t.Fatalf("agent enter 1: %v", err)
	}
	assertAdmissionRejected(t, a.Enter(agentID))
	if err := a.Enter(detailID); err != nil {
		t.Fatalf("detail lane should still enter: %v", err)
	}
}

func TestAdmissionMultiClusterCountsEachName(t *testing.T) {
	a := NewAdmission(AdmissionLimits{Total: 8, Agent: 8, Subject: 8, Cluster: 1})
	if err := a.Enter(QueryIdentity{Subject: "u1", Cluster: "c1,c2", Lane: LaneDetail}); err != nil {
		t.Fatalf("multi cluster enter: %v", err)
	}
	assertAdmissionRejected(t, a.Enter(QueryIdentity{Subject: "u2", Cluster: "c1", Lane: LaneDetail}))
	if err := a.Enter(QueryIdentity{Subject: "u2", Cluster: "c3", Lane: LaneDetail}); err != nil {
		t.Fatalf("c3 should enter: %v", err)
	}
}

func TestAdmissionNilSafeAndDefaults(t *testing.T) {
	var a *Admission
	if err := a.Enter(QueryIdentity{Subject: "u1", Cluster: "c1"}); err != nil {
		t.Fatalf("nil admission must allow: %v", err)
	}
	a.Leave(QueryIdentity{Subject: "u1", Cluster: "c1"})

	full := NewAdmission(AdmissionLimits{})
	def := DefaultAdmissionLimits()
	if full.limits != def {
		t.Fatalf("zero limits=%+v, want defaults %+v", full.limits, def)
	}
}
