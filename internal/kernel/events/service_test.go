package events_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/kernel/events"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/eventbus"
)

func TestServiceRejectsNilDBAndInvalidInputs(t *testing.T) {
	ctx := t.Context()
	svc := events.NewService(nil)

	if _, err := svc.LeaseEventRelay(ctx); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("LeaseEventRelay(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.CompleteEventRelay(ctx, eventbus.Lease{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("CompleteEventRelay(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.RetryEventRelay(ctx, eventbus.Lease{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("RetryEventRelay(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.BlockEventRelay(ctx, eventbus.Lease{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("BlockEventRelay(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.RebuildBrokerProjection(ctx); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("RebuildBrokerProjection(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.EventBacklogSnapshot(ctx); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("EventBacklogSnapshot(nil) = %v, want ErrNilDB", err)
	}

	if _, err := svc.InspectEventPipeline(ctx, ".."); err == nil {
		t.Fatal("InspectEventPipeline accepted invalid topic")
	}
	if _, err := svc.InspectEventPipeline(ctx, "ones.events.v1"); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("InspectEventPipeline(nil) = %v, want ErrNilDB", err)
	}

	if err := svc.QuarantineBrokerEvent(ctx, "..", 0, 0, "invalid_envelope"); err == nil {
		t.Fatal("QuarantineBrokerEvent accepted invalid stream")
	}
	if err := svc.QuarantineBrokerEvent(ctx, "ones.events.v1", 0, 0, "unexpected"); err == nil {
		t.Fatal("QuarantineBrokerEvent accepted invalid reason")
	}
	if err := svc.QuarantineBrokerEvent(ctx, "ones.events.v1", 0, 0, "invalid_envelope"); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("QuarantineBrokerEvent(nil) = %v, want ErrNilDB", err)
	}

	validSource := eventbus.BrokerSource{
		ClusterID: "cluster-a",
		TopicID:   "d268e0ac-14ae-454e-b65e-8dcd5b934040",
		Topic:     "ones.events.v1",
		GroupID:   "ones-group",
	}
	if err := svc.CheckBrokerOffsets(ctx, eventbus.BrokerSource{}, map[int32]int64{0: 1}); err == nil {
		t.Fatal("CheckBrokerOffsets accepted invalid source")
	}
	if err := svc.CheckBrokerOffsets(ctx, validSource, map[int32]int64{-1: 1}); err == nil {
		t.Fatal("CheckBrokerOffsets accepted negative partition")
	}
	if err := svc.CheckBrokerOffsets(ctx, validSource, map[int32]int64{0: -1}); err != nil {
		t.Fatalf("CheckBrokerOffsets with negative offset = %v, want nil", err)
	}
	if err := svc.CheckBrokerOffsets(ctx, validSource, map[int32]int64{0: 1}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("CheckBrokerOffsets(nil) = %v, want ErrNilDB", err)
	}

	validEvent := eventbus.Event{
		EventID:       "evt-1",
		TenantID:      "tenant-1",
		ScopeKind:     eventbus.ProjectScope,
		ScopeID:       "project-1",
		Type:          "work_item.created",
		SchemaVersion: 1,
		Sequence:      1,
		OccurredAt:    time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC),
	}
	if err := svc.ProjectBrokerEvent(ctx, eventbus.Event{}); err == nil {
		t.Fatal("ProjectBrokerEvent accepted invalid event")
	}
	if err := svc.ProjectBrokerEvent(ctx, validEvent); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("ProjectBrokerEvent(nil) = %v, want ErrNilDB", err)
	}

	if _, err := svc.ApplyBrokerRecord(ctx, eventbus.BrokerRecord{Source: validSource, Partition: 0, Offset: math.MaxInt64, Event: validEvent}); err == nil {
		t.Fatal("ApplyBrokerRecord accepted MaxInt64 offset")
	}
	if _, err := svc.ApplyBrokerRecord(ctx, eventbus.BrokerRecord{Source: validSource, Partition: 0, Offset: 1, Event: validEvent}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("ApplyBrokerRecord(nil) = %v, want ErrNilDB", err)
	}
}

func TestEventOriginSQLMatchesExpectedClauses(t *testing.T) {
	for _, clause := range []string{
		"audit.actor_automation_run_id IS NULL",
		"audit.caused_by_automation_run_id IS NULL",
		"audit.actor_cross_space_sync_job_id IS NULL",
	} {
		if !strings.Contains(events.EventOriginSQL, clause) {
			t.Fatalf("EventOriginSQL missing %q: %s", clause, events.EventOriginSQL)
		}
	}
}
