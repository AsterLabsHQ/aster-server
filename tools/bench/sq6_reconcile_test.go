package bench

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestSQ6ExactEventLedger(t *testing.T) {
	effects := []sq6ExpectedEffect{
		{ProjectID: "p", RequestID: "comment", Type: sq6CommentCreated, ResourceID: "comment-id"},
		{ProjectID: "p", RequestID: "comment", Type: eventmodel.RecordCommentMentionedEvent, ResourceID: "record-id", MentionRecipient: "member"},
		{ProjectID: "p", RequestID: "assign", Type: eventmodel.RecordAssigneesChangedEvent, ResourceID: "record-id", RuleID: "assignment", RuleRevision: 2, AutomationRecipient: "member"},
	}
	rule := sq6RuleKey{"p", "assignment", 2}
	checkpoint := sq6Checkpoint{
		StreamSequences: map[string]int64{"p": 10},
		rules:           map[sq6RuleKey]sq6RuleProgress{rule: {eventType: eventmodel.RecordAssigneesChangedEvent, sequence: 9}},
	}
	events := make([]sq6ObservedEvent, len(effects))
	for i, effect := range effects {
		events[i] = sq6ObservedEvent{
			key: effect.key(), id: effect.Type, outboxType: effect.Type, relayType: effect.Type, commentID: "comment-id",
			position: 33 + int64(i), sequence: 11 + int64(i),
			hasAudit: true, hasOutbox: true, hasRelay: true, validEnvelope: true, visible: eventmodel.Supports(effect.Type), published: true,
		}
	}
	snapshot := map[string]int64{"p": 13}
	var good sq6Reconciliation
	ledger := good.checkEvents(checkpoint, snapshot, effects, events)
	if good.MismatchCount != 0 || len(ledger.relay) != 3 || len(ledger.customer) != 2 || ledger.rules[rule].sequence != 13 {
		t.Fatalf("clean ledger: %+v, relay=%v, customer=%v, watermarks=%v", good, ledger.relay, ledger.customer, ledger.rules)
	}
	for _, tc := range []struct {
		name, note string
		mutate     func([]sq6ObservedEvent) []sq6ObservedEvent
	}{
		{"lost", "missing event", func(out []sq6ObservedEvent) []sq6ObservedEvent { return out[1:] }},
		{"unknown", "unexpected event", func(out []sq6ObservedEvent) []sq6ObservedEvent {
			extra := out[0]
			extra.id, extra.key.requestID, extra.sequence = "other", "other-request", 14
			return append(out, extra)
		}},
		{"wrong project linkage", "unexpected event", func(out []sq6ObservedEvent) []sq6ObservedEvent {
			out[0].key.projectID = "other-project"
			return out
		}},
		{"bad metadata", "invalid event envelope", func(out []sq6ObservedEvent) []sq6ObservedEvent {
			out[0].visible = true
			return out
		}},
		{"duplicate event", "duplicate or unpaired", func(out []sq6ObservedEvent) []sq6ObservedEvent {
			return append(out, out[0])
		}},
		{"unpaired outbox", "duplicate or unpaired", func(out []sq6ObservedEvent) []sq6ObservedEvent {
			out[0].hasOutbox = false
			return out
		}},
		{"wrong relay sequence", "relay sequence", func(out []sq6ObservedEvent) []sq6ObservedEvent {
			out[0].sequence++
			return out
		}},
		{"wrong mention comment", "wrong comment", func(out []sq6ObservedEvent) []sq6ObservedEvent {
			out[1].commentID = "other-comment"
			return out
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bad sq6Reconciliation
			bad.checkEvents(checkpoint, snapshot, effects, tc.mutate(append([]sq6ObservedEvent(nil), events...)))
			if bad.MismatchCount == 0 || !strings.Contains(strings.Join(bad.Notes, "\n"), tc.note) {
				t.Fatalf("missing %q discrepancy: %+v", tc.note, bad)
			}
		})
	}
}

func TestSQ6ExactDeliveryReconciliation(t *testing.T) {
	checkpoint := sq6Checkpoint{StreamSequences: map[string]int64{"p": 2}}
	public := sq6DeliveryEvent{ProjectID: "p", EventID: "public", Sequence: 3}
	internal := sq6DeliveryEvent{ProjectID: "p", EventID: "internal", Sequence: 4}
	ledger := sq6EventLedger{
		relay: []sq6DeliveryEvent{public, internal}, customer: []sq6DeliveryEvent{public}, tails: map[string]int64{"p": 4},
	}
	clean := func() sq6DeliveryEvidence {
		return sq6DeliveryEvidence{
			BaselineSequence: map[string]int64{"p": 2}, CutoffSequence: map[string]int64{"p": 4},
			PullAckSequence: map[string]int64{"p": 3}, WebhookProgress: map[string]int64{"p": 4},
			Relay: []sq6DeliveryEvent{public, internal}, RelayPublished: []sq6DeliveryEvent{public, internal},
			Pull: []sq6DeliveryEvent{public}, Webhook: []sq6DeliveryEvent{public}, WebhookDelivered: []sq6DeliveryEvent{public},
		}
	}
	var good sq6Reconciliation
	good.checkDelivery(checkpoint, ledger, clean())
	if good.MismatchCount != 0 {
		t.Fatalf("clean delivery: %+v", good)
	}
	for _, tc := range []struct {
		name, note string
		mutate     func(*sq6DeliveryEvidence)
	}{
		{"missing acknowledgement", "relay published missing", func(d *sq6DeliveryEvidence) { d.RelayPublished = d.RelayPublished[:1] }},
		{"duplicate", "webhook receiver unexpected or duplicate", func(d *sq6DeliveryEvidence) { d.Webhook = append(d.Webhook, public) }},
		{"wrong sequence", "pull unexpected or duplicate", func(d *sq6DeliveryEvidence) { d.Pull[0].Sequence++ }},
		{"reversed", "relay receiver out-of-order", func(d *sq6DeliveryEvidence) { d.Relay[0], d.Relay[1] = d.Relay[1], d.Relay[0] }},
		{"unexpected internal event", "webhook delivered unexpected or duplicate", func(d *sq6DeliveryEvidence) {
			d.WebhookDelivered = append(d.WebhookDelivered, internal)
		}},
		{"webhook progress regressed", "webhook dispatch watermark", func(d *sq6DeliveryEvidence) { d.WebhookProgress["p"]-- }},
		{"checkpoint skipped", "pull acknowledge", func(d *sq6DeliveryEvidence) { d.PullAckSequence["p"] = 4 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delivery := clean()
			tc.mutate(&delivery)
			var bad sq6Reconciliation
			bad.checkDelivery(checkpoint, ledger, delivery)
			if bad.MismatchCount == 0 || !strings.Contains(strings.Join(bad.Notes, "\n"), tc.note) {
				t.Fatalf("missing %q discrepancy: %+v", tc.note, bad)
			}
		})
	}
}

func TestSQ6ExactNotificationsAndRunReceipts(t *testing.T) {
	mention := sq6MentionKey{"p", "mention-event", "record", "comment", "member"}
	run := sq6RunKey{sq6RuleKey{"p", "rule", 7}, "assignee-event"}
	clean := func() (sq6EventLedger, []sq6ObservedMention, []sq6ObservedRun, []sq6ObservedAutomationNotification) {
		return sq6EventLedger{
				mentions: map[sq6MentionKey]bool{mention: true},
				runs:     map[sq6RunKey]sq6RunExpectation{run: {"record", "member", 300}},
			}, []sq6ObservedMention{{mention, true}}, []sq6ObservedRun{{run, "successful-run", "record", "succeeded", 300}},
			[]sq6ObservedAutomationNotification{{"p", "successful-run", "member", true}}
	}
	var good sq6Reconciliation
	good.checkNotifications(clean())
	if good.MismatchCount != 0 || good.AutomationRuns != 1 || good.AutomationNotifications != 1 || good.MentionNotifications != 1 {
		t.Fatalf("clean notifications: %+v", good)
	}
	ledger, mentions, runs, notifications := clean()
	mentions[0].key.recipient = "wrong-member"
	runs[0].status = "skipped"
	notifications[0].headerValid = false
	notifications = append(notifications, sq6ObservedAutomationNotification{"p", "other-run", "member", true})
	var bad sq6Reconciliation
	bad.checkNotifications(ledger, mentions, runs, notifications)
	if bad.MismatchCount != 5 {
		t.Fatalf("want five distinguishable receipt/notification discrepancies: %+v", bad)
	}
}

func TestSQ6ExactPostgresLedgerIncludesUnexpectedAuditAndExcludesOldEvents(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	if _, err := seedDatabase(ctx, db, SeedOptions{Scale: tinyTestScale, Seed: 23, Verify: true}); err != nil {
		t.Fatal(err)
	}
	manifest, err := LoadManifest(ctx, db, "")
	if err != nil {
		t.Fatal(err)
	}
	service := providers.NewWorkItemService(platformdb.NewTxManager(db), providers.NewCrossSpaceService(db).Hooks())
	create := func(projectID, requestID string) workitemmodel.Record {
		t.Helper()
		actor := manifest.Admin
		actor.RequestID = requestID
		record, err := service.CreateRecord(ctx, actor, projectID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", WorkflowID: "requirement-flow", Title: requestID,
			Values: map[string]json.RawMessage{
				"requirement_priority": json.RawMessage(`"high"`),
				"requirement_category": json.RawMessage(`"feature"`),
				"requirement_score":    json.RawMessage(`500`),
			},
			TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
		}, "")
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	project, excludedProject := manifest.ProjectIDs[0], manifest.ProjectIDs[1]
	create(project, "before-checkpoint")
	checkpoint, err := takeSQ6Checkpoint(ctx, db, manifest.TenantID, []string{project})
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.StreamSequences[project] == 0 || checkpoint.OutboxPosition == 0 {
		t.Fatalf("checkpoint missed existing events: %+v", checkpoint)
	}
	record := create(project, "after-checkpoint")
	create(excludedProject, "unrelated-project")
	// The source audit has no foreign key requiring an outbox row. This
	// deliberate orphan must still appear in the scoped SQL observations.
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_events
		(id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,details,occurred_at)
		VALUES ('orphan-audit',$1,$2,$3,'unreported-operation','work_item.updated','work_item',$4,'{}',clock_timestamp())`,
		manifest.TenantID, project, manifest.Admin.MemberID(), record.ID); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	events, err := readSQ6Events(ctx, tx, manifest.TenantID, []string{project}, checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].id != "orphan-audit" || !events[0].hasAudit || events[0].hasOutbox || events[0].hasRelay ||
		events[1].key.requestID != "after-checkpoint" || !events[1].validEnvelope ||
		events[1].sequence != checkpoint.StreamSequences[project]+1 {
		t.Fatalf("did not isolate event and orphan after checkpoint: %+v", events)
	}
	report := sq6Reconciliation{}
	events[1].published = true // this test exercises SQL scoping without a relay worker
	ledger := report.checkEvents(checkpoint, map[string]int64{project: events[1].sequence}, []sq6ExpectedEffect{{
		ProjectID: project, RequestID: "after-checkpoint", Type: "work_item.created", ResourceID: record.ID,
	}}, events)
	if report.MismatchCount != 2 || len(ledger.relay) != 1 || !strings.Contains(strings.Join(report.Notes, "\n"), "unreported-operation") {
		t.Fatalf("unexpected audit did not produce exact discrepancy: %+v, ledger %+v", report, ledger)
	}
}
