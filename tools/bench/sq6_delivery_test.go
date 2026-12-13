package bench

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func TestSQ6DeliveryReconcilesRealCursorAndTerminalSinksOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	conn := pgfixture.Open(t, ctx)
	if _, err := seedDatabase(ctx, conn, SeedOptions{Scale: tinyTestScale, Seed: 11, Verify: true}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(ctx, conn, "")
	if err != nil {
		t.Fatal(err)
	}
	service := providers.NewWorkItemService(platformdb.NewTxManager(conn), providers.NewCrossSpaceService(conn).Hooks())
	create := func(project, title string) workitembiz.Record {
		t.Helper()
		rec, err := service.CreateRecord(ctx, m.Admin, project, workitembiz.CreateWorkItemInput{
			TypeID: "requirement", Title: title,
			Values: map[string]json.RawMessage{
				"requirement_priority": json.RawMessage(`"high"`),
				"requirement_category": json.RawMessage(`"feature"`),
				"requirement_score":    json.RawMessage(`500`),
			},
		}, "")
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	project, peer := m.ProjectIDs[0], m.ProjectIDs[1]
	create(project, "Before checkpoint")
	delivery, err := prepareSQ6Delivery(ctx, conn, m, []string{project, peer}, []string{"work_item.created"})
	if err != nil {
		t.Fatal(err)
	}
	if delivery.BaselineSequence[project] == 0 {
		t.Fatal("expected the first create before the checkpoint")
	}
	// Start polling only after writing more than one full pull page.
	const mainCreated = sq6PullPageSize + 5
	var last workitembiz.Record
	for i := range mainCreated {
		last = create(project, fmt.Sprintf("Paged event %d", i))
	}
	create(peer, "Second scope")
	if _, err := service.CreateRecordComment(ctx, m.Admin, project, last.ID, workitembiz.CreateRecordCommentInput{Body: "Internal-only filtered tail"}, ""); err != nil {
		t.Fatal(err)
	}
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- delivery.Run(workerCtx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("delivery worker: %v", err)
		}
	})
	evidence, err := delivery.Drain(ctx)
	if err != nil {
		t.Fatalf("drain: %v, observations=%d/%d/%d pending=%d/%d anomalies=%v", err,
			len(evidence.Relay), len(evidence.Pull), len(evidence.Webhook), evidence.RelayPending, evidence.WebhookPending, evidence.Anomalies)
	}
	if len(evidence.Relay) != mainCreated+2 || len(evidence.Pull) != mainCreated+1 || len(evidence.Webhook) != mainCreated+1 || evidence.AnomalyCount != 0 {
		t.Fatalf("unexpected evidence totals: relay=%d pull=%d webhook=%d anomalies=%v", len(evidence.Relay), len(evidence.Pull), len(evidence.Webhook), evidence.Anomalies)
	}
	assertLane := func(want, got []sq6DeliveryEvent) {
		t.Helper()
		if !slices.Equal(want, got) {
			t.Fatalf("durable and observed lanes differ: durable=%d observed=%d", len(want), len(got))
		}
	}
	order := func(a, b sq6DeliveryEvent) int {
		if projectOrder := strings.Compare(a.ProjectID, b.ProjectID); projectOrder != 0 {
			return projectOrder
		}
		return cmp.Compare(a.Sequence, b.Sequence)
	}
	slices.SortFunc(evidence.Relay, order)
	slices.SortFunc(evidence.Webhook, order)
	slices.SortFunc(evidence.Pull, order)
	assertLane(evidence.RelayPublished, evidence.Relay)
	assertLane(evidence.WebhookDelivered, evidence.Webhook)
	assertLane(evidence.Pull, evidence.Webhook)
	if evidence.PullAckSequence[project]+1 != evidence.CutoffSequence[project] || evidence.WebhookProgress[project] != evidence.CutoffSequence[project] ||
		evidence.PullAckSequence[peer] != evidence.CutoffSequence[peer] {
		t.Fatalf("filtered tail was acknowledged incorrectly: pull=%v webhook=%v cutoff=%v", evidence.PullAckSequence, evidence.WebhookProgress, evidence.CutoffSequence)
	}
	// A duplicate or wrong-scope receipt must fail sign-off even after DB queues are drained.
	delivery.record("pull", sq6SinkReceipt{event: evidence.Pull[0]})
	if err := delivery.Publish(ctx, eventbus.Event{TenantID: m.TenantID, ScopeKind: eventbus.ProjectScope, ScopeID: "wrong-project", Sequence: 1}); err == nil {
		t.Fatal("unexpected scope accepted by relay publisher")
	}
	if duplicate, err := delivery.Drain(ctx); err == nil || duplicate.AnomalyCount != 2 {
		t.Fatalf("expected duplicate and scope evidence to fail drain, got err=%v anomalies=%v", err, duplicate.Anomalies)
	}
}
