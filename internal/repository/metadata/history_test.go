package metadata_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mexirica/strata/internal/repository/metadata"
	"github.com/mexirica/strata/internal/storage"
	teststorage "github.com/mexirica/strata/internal/testkit/storage"
)

func TestMaintenanceHistory_GoldenAndValidation(t *testing.T) {
	const golden = `{"version":1,"started_at":"2026-09-24T12:00:00Z","completed_at":"2026-09-24T12:01:00Z","outcome":"success"}`
	for _, tc := range []struct {
		name    string
		data    string
		invalid bool
	}{
		{name: "missing"},
		{name: "valid", data: golden},
		{name: "malformed", data: `{`, invalid: true},
		{name: "unsupported", data: `{"version":2,"started_at":"2026-09-24T12:00:00Z","completed_at":"2026-09-24T12:01:00Z","outcome":"success"}`, invalid: true},
		{name: "missing timestamps", data: `{"version":1,"outcome":"success"}`, invalid: true},
		{name: "reversed timestamps", data: `{"version":1,"started_at":"2026-09-24T12:01:00Z","completed_at":"2026-09-24T12:00:00Z","outcome":"success"}`, invalid: true},
		{name: "unsupported outcome", data: `{"version":1,"started_at":"2026-09-24T12:00:00Z","completed_at":"2026-09-24T12:01:00Z","outcome":"unknown"}`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := storage.NewInMemoryBadger()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			store, err := metadata.NewStore(db)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tc.data != "" {
				if err := db.Put(ctx, []byte("repository:maintenance:gc"), []byte(tc.data)); err != nil {
					t.Fatal(err)
				}
			}
			history, err := store.MaintenanceHistory(ctx)
			if tc.invalid {
				if !errors.Is(err, metadata.ErrCorruptedRepositoryMetadata) {
					t.Fatalf("invalid history: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if history.Scrub != nil || history.Backup != nil || (history.GC == nil) != (tc.data == "") {
				t.Fatalf("history: %+v", history)
			}
			if history.GC == nil {
				return
			}
			if err := store.RecordMaintenance(ctx, "backup", *history.GC); err != nil {
				t.Fatal(err)
			}
			encoded, err := db.Get(ctx, []byte("repository:maintenance:backup"))
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != golden {
				t.Fatalf("encoded history = %s", encoded)
			}
			failed := *history.GC
			failed.Outcome = "failure"
			failed.CompletedAt = failed.CompletedAt.Add(time.Minute)
			if err := store.RecordMaintenance(ctx, "gc", failed); err != nil {
				t.Fatal(err)
			}
			updated, err := store.MaintenanceHistory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if updated.GC.Outcome != "failure" || !updated.GC.CompletedAt.Equal(failed.CompletedAt) {
				t.Fatalf("latest history not replaced: %+v", updated)
			}
		})
	}
}

func TestMaintenanceHistory_PropagatesStorageFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		operation teststorage.Operation
		phase     teststorage.Phase
	}{
		{name: "read failure", operation: teststorage.OpGet, phase: teststorage.Before},
		{name: "write failure", operation: teststorage.OpPut, phase: teststorage.Before},
		{name: "committed write failure", operation: teststorage.OpPut, phase: teststorage.After},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db := newStore(t)
			failing := teststorage.NewFailureStore(db, teststorage.Rule{Operation: tc.operation, Phase: tc.phase, FailOn: []int{1}})
			store, err := metadata.NewStore(failing)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tc.operation == teststorage.OpGet {
				_, err = store.MaintenanceHistory(ctx)
			} else {
				started := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
				err = store.RecordMaintenance(ctx, "gc", metadata.MaintenanceRun{Version: 1, StartedAt: started, CompletedAt: started.Add(time.Minute), Outcome: "success"})
			}
			if !errors.Is(err, teststorage.ErrInjectedFailure) {
				t.Fatalf("storage error lost: %v", err)
			}
			if tc.phase == teststorage.After {
				if _, err := db.Get(ctx, []byte("repository:maintenance:gc")); err != nil {
					t.Fatalf("committed history disappeared: %v", err)
				}
			}
		})
	}
}
