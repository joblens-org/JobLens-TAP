package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func adminBatchFixture(id string, created time.Time) AdminBatchRecord {
	return AdminBatchRecord{
		ID: id, Actor: "admin-a", IdempotencyKey: "key-" + id, RequestHash: "hash-" + id,
		ClusterName: "cluster-a", Status: "queued", Payload: json.RawMessage(`{"items":[{"node":"n1","status":"queued"},{"node":"n2","status":"queued"}]}`),
		CreatedAt: created, UpdatedAt: created,
	}
}

func TestAdminBatchPersistsPerNodeOutcomesAcrossRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "batches.db")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 9, 23, 10, 0, 0, 123456789, time.FixedZone("UTC+8", 8*3600))
	record := adminBatchFixture("batch-restart", createdAt)
	stored, created, err := first.CreateAdminBatch(ctx, record)
	if err != nil || !created || stored.ID != record.ID {
		_ = first.Close()
		t.Fatalf("record=%+v created=%v err=%v", stored, created, err)
	}
	record.Status = "partial"
	record.Payload = json.RawMessage(`{"items":[{"node":"n1","status":"succeeded"},{"node":"n2","status":"failed","error":"agent offline"}]}`)
	record.UpdatedAt = createdAt.Add(3 * time.Second)
	if err := first.UpdateAdminBatch(ctx, record); err != nil {
		_ = first.Close()
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.GetAdminBatch(ctx, record.ID)
	if err != nil || got == nil || got.Status != "partial" || string(got.Payload) != string(record.Payload) || !got.CreatedAt.Equal(createdAt) || !got.UpdatedAt.Equal(record.UpdatedAt) {
		t.Fatalf("reopened=%+v err=%v", got, err)
	}
	byKey, err := reopened.FindAdminBatchByKey(ctx, record.Actor, record.IdempotencyKey)
	if err != nil || byKey == nil || byKey.ID != record.ID || string(byKey.Payload) != string(record.Payload) {
		t.Fatalf("byKey=%+v err=%v", byKey, err)
	}
	if absent, err := reopened.FindAdminBatchByKey(ctx, "other-admin", record.IdempotencyKey); err != nil || absent != nil {
		t.Fatalf("other actor=%+v err=%v", absent, err)
	}
	if absent, err := reopened.GetAdminBatch(ctx, "absent"); err != nil || absent != nil {
		t.Fatalf("missing record=%+v err=%v", absent, err)
	}
}

func TestAdminBatchConcurrentCreateDeduplicatesAcrossStores(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shared-batches.db")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	const callers = 24
	start := make(chan struct{})
	type outcome struct {
		record  AdminBatchRecord
		created bool
		err     error
	}
	results := make(chan outcome, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			record := adminBatchFixture(fmt.Sprintf("candidate-%02d", i), time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))
			record.IdempotencyKey, record.RequestHash = "same-key", "same-request"
			store := first
			if i%2 == 1 {
				store = second
			}
			got, created, err := store.CreateAdminBatch(ctx, record)
			results <- outcome{got, created, err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	winner, createdCount := "", 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if winner == "" {
			winner = result.record.ID
		}
		if result.record.ID != winner {
			t.Fatalf("duplicate batch: got=%q winner=%q", result.record.ID, winner)
		}
		if result.created {
			createdCount++
		}
	}
	if createdCount != 1 {
		t.Fatalf("created=%d want 1", createdCount)
	}
	listed, err := second.ListAdminBatches(ctx, 100)
	if err != nil || len(listed) != 1 || listed[0].ID != winner {
		t.Fatalf("listed=%+v err=%v", listed, err)
	}
}

func TestAdminBatchIdempotencyHashConflictCannotReplaceRecord(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	record := adminBatchFixture("first", time.Now())
	if _, created, err := s.CreateAdminBatch(ctx, record); err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	conflict := record
	conflict.ID, conflict.RequestHash, conflict.ClusterName = "second", "different-request", "other-cluster"
	conflict.Payload = json.RawMessage(`{"items":[]}`)
	if _, created, err := s.CreateAdminBatch(ctx, conflict); !errors.Is(err, ErrAdminBatchConflict) || created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	replayed, created, err := s.CreateAdminBatch(ctx, record)
	if err != nil || created || replayed.ID != "first" || string(replayed.Payload) != string(record.Payload) || replayed.ClusterName != "cluster-a" {
		t.Fatalf("replay=%+v created=%v err=%v", replayed, created, err)
	}
	conflict.Actor = "other-admin"
	if _, created, err := s.CreateAdminBatch(ctx, conflict); err != nil || !created {
		t.Fatalf("independent actor created=%v err=%v", created, err)
	}
}

func TestAdminBatchUpdatePreservesImmutableFields(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	createdAt := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	record := adminBatchFixture("immutable", createdAt)
	if _, _, err := s.CreateAdminBatch(ctx, record); err != nil {
		t.Fatal(err)
	}
	mutated := record
	mutated.Actor, mutated.IdempotencyKey, mutated.RequestHash, mutated.ClusterName = "other", "new-key", "new-hash", "new-cluster"
	mutated.CreatedAt = createdAt.Add(time.Hour)
	mutated.Status, mutated.Payload, mutated.UpdatedAt = "running", json.RawMessage(`{"items":[{"node":"n1","status":"running"}]}`), createdAt.Add(time.Minute)
	if err := s.UpdateAdminBatch(ctx, mutated); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetAdminBatch(ctx, record.ID)
	if err != nil || got == nil {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if got.Actor != record.Actor || got.IdempotencyKey != record.IdempotencyKey || got.RequestHash != record.RequestHash || got.ClusterName != record.ClusterName || !got.CreatedAt.Equal(record.CreatedAt) {
		t.Fatalf("immutable fields changed: %+v", got)
	}
	if got.Status != "running" || string(got.Payload) != string(mutated.Payload) || !got.UpdatedAt.Equal(mutated.UpdatedAt) {
		t.Fatalf("mutable fields not saved: %+v", got)
	}
	mutated.ID = "absent"
	if err := s.UpdateAdminBatch(ctx, mutated); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing update err=%v", err)
	}
}

func TestAdminBatchListOrdersByCreationTimeAndBoundsLimit(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	base := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	for i := range 103 {
		record := adminBatchFixture(fmt.Sprintf("batch-%03d", i), base.Add(time.Duration(i)*time.Nanosecond))
		if _, _, err := s.CreateAdminBatch(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	for _, limit := range []int{2, 0, -1} {
		got, err := s.ListAdminBatches(ctx, limit)
		wantLength := 2
		if limit <= 0 {
			wantLength = 100
		}
		if err != nil || len(got) != wantLength || got[0].ID != "batch-102" || got[1].ID != "batch-101" {
			t.Fatalf("limit=%d listed=%+v err=%v", limit, got, err)
		}
	}
	old, err := s.GetAdminBatch(ctx, "batch-000")
	if err != nil {
		t.Fatal(err)
	}
	old.UpdatedAt = base.Add(time.Hour)
	if err := s.UpdateAdminBatch(ctx, *old); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListAdminBatches(ctx, 1)
	if err != nil || len(got) != 1 || got[0].ID != "batch-102" {
		t.Fatalf("old update reordered history: %+v err=%v", got, err)
	}
}

func TestAdminBatchRejectsInvalidJSONWithoutLosingCheckpoint(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	record := adminBatchFixture("valid-json", time.Now())
	if _, _, err := s.CreateAdminBatch(ctx, record); err != nil {
		t.Fatal(err)
	}
	invalid := record
	invalid.Status, invalid.Payload = "done", json.RawMessage(`{"items":`)
	if err := s.UpdateAdminBatch(ctx, invalid); err == nil {
		t.Fatal("invalid checkpoint must fail")
	}
	got, err := s.GetAdminBatch(ctx, record.ID)
	if err != nil || got.Status != record.Status || string(got.Payload) != string(record.Payload) {
		t.Fatalf("checkpoint=%+v err=%v", got, err)
	}
	invalid.ID, invalid.IdempotencyKey = "invalid-json", "new-key"
	if _, _, err := s.CreateAdminBatch(ctx, invalid); err == nil {
		t.Fatal("invalid initial payload must fail")
	}
}

func TestActiveAdminBatchCursorTraversesMoreThanThousandAndExcludesTerminal(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	createdAt := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	activeStatuses := []string{"queued", "running", "waiting_samples"}
	for i := range 1155 {
		record := adminBatchFixture(fmt.Sprintf("batch-%04d", i), createdAt.Add(time.Duration(i)*time.Second))
		record.Status = activeStatuses[i%len(activeStatuses)]
		if i >= 1105 {
			record.Status = "completed"
			if i%2 == 0 {
				record.Status = "interrupted"
			}
		}
		if _, _, err := s.CreateAdminBatch(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ListActiveAdminBatches(ctx, "", 1000)
	if err != nil || len(first) != 1000 || first[0].ID != "batch-0000" || first[999].ID != "batch-0999" {
		t.Fatalf("first page count=%d err=%v", len(first), err)
	}
	second, err := s.ListActiveAdminBatches(ctx, first[len(first)-1].ID, 1000)
	if err != nil || len(second) != 105 || second[0].ID != "batch-1000" || second[104].ID != "batch-1104" {
		t.Fatalf("second page count=%d err=%v", len(second), err)
	}
	for _, row := range append(first, second...) {
		if row.Status == "completed" || row.Status == "interrupted" {
			t.Fatalf("terminal batch returned: %+v", row)
		}
	}
	last, err := s.ListActiveAdminBatches(ctx, second[len(second)-1].ID, 1000)
	if err != nil || len(last) != 0 {
		t.Fatalf("after final page=%+v err=%v", last, err)
	}
	for _, tc := range []struct{ limit, want int }{{0, 200}, {-1, 200}, {2000, 1000}} {
		page, err := s.ListActiveAdminBatches(ctx, "", tc.limit)
		if err != nil || len(page) != tc.want || page[0].ID != "batch-0000" {
			t.Fatalf("limit=%d count=%d err=%v", tc.limit, len(page), err)
		}
	}
}

func TestActiveAdminBatchCursorDoesNotSkipWhenEarlierRowsComplete(t *testing.T) {
	s := mustOpenTemp(t)
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c"} {
		if _, _, err := s.CreateAdminBatch(ctx, adminBatchFixture(id, time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ListActiveAdminBatches(ctx, "", 1)
	if err != nil || len(first) != 1 || first[0].ID != "a" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	finished := first[0]
	finished.Status = "completed"
	if err := s.UpdateAdminBatch(ctx, finished); err != nil {
		t.Fatal(err)
	}
	remaining, err := s.ListActiveAdminBatches(ctx, first[0].ID, 2)
	if err != nil || len(remaining) != 2 || remaining[0].ID != "b" || remaining[1].ID != "c" {
		t.Fatalf("remaining=%+v err=%v", remaining, err)
	}
}
