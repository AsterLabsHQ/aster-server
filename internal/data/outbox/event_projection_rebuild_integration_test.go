package outbox_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestRebuildBrokerProjectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	events := outbox.NewService(platformdb.NewTxManager(db))
	source, first := brokerOffsetFixture()
	pending := first
	pending.EventID, pending.Sequence = "rebuild-pending", 2
	last := first
	last.EventID, last.Sequence = "rebuild-last-published", 3
	space := first
	space.ScopeKind, space.ScopeID, space.Type = eventbusbiz.SpaceScope, "rebuild-space", "space.settings_updated"
	seedBrokerProjectionHistory(t, db, first, pending, last, space)
	_, err := db.ExecContext(ctx, `UPDATE event_relay_queue SET published_at=statement_timestamp() WHERE event_id=ANY($1::text[])`,
		[]string{first.EventID, last.EventID})
	must(t, err)

	applyBrokerOffsetFixture(t, events, eventbusbiz.BrokerRecord{Source: source, Partition: 0, Offset: 5, Event: first}, "")
	applyBrokerOffsetFixture(t, events, eventbusbiz.BrokerRecord{Source: source, Partition: 0, Offset: 6, QuarantineReason: "invalid_key"}, "invalid_key")
	applyBrokerOffsetFixture(t, events, eventbusbiz.BrokerRecord{Source: source, Partition: 0, Offset: 7, Event: pending}, "")
	_, err = db.ExecContext(ctx, `INSERT INTO event_projection_inbox
		(consumer,tenant_id,event_id,scope_kind,scope_id,sequence,event_type,schema_version,occurred_at)
		SELECT consumer,tenant_id,'rebuild-stale-branch',scope_kind,scope_id,3,event_type,schema_version,occurred_at
		FROM event_projection_inbox WHERE (consumer,tenant_id,event_id)=($1,$2,$3)
		UNION ALL
		SELECT 'other-projection',tenant_id,event_id,scope_kind,scope_id,sequence,event_type,schema_version,occurred_at
		FROM event_projection_inbox WHERE (consumer,tenant_id,event_id)=($1,$2,$3)`,
		activityConsumer, first.TenantID, first.EventID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO event_projection_counts
		(consumer,tenant_id,scope_kind,scope_id,event_type,event_count,latest_sequence)
		SELECT 'other-projection',tenant_id,scope_kind,scope_id,event_type,7,latest_sequence
		FROM event_projection_counts WHERE (consumer,tenant_id)=($1,$2)`, activityConsumer, first.TenantID)
	must(t, err)

	_, err = db.ExecContext(ctx, `ALTER TABLE event_projection_counts ADD CONSTRAINT fixture_block_rebuild CHECK (latest_sequence <> 3)`)
	must(t, err)
	_, err = events.RebuildBrokerProjection(ctx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "fixture_block_rebuild" {
		t.Fatalf("expected blocked rebuild, got %v", err)
	}
	var stale bool
	var projectCount, latest int64
	checkProjection := func() {
		t.Helper()
		must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event_projection_inbox WHERE (consumer,event_id)=($1,'rebuild-stale-branch')),
			event_count,latest_sequence FROM event_projection_counts
			WHERE (consumer,tenant_id,scope_kind,scope_id,event_type)=($1,$2,$3,$4,$5)`,
			activityConsumer, first.TenantID, first.ScopeKind, first.ScopeID, first.Type).Scan(&stale, &projectCount, &latest))
	}
	checkProjection()
	if !stale || projectCount != 2 || latest != 2 {
		t.Fatalf("failed rebuild changed existing inbox/counts: stale=%v count=%d latest=%d", stale, projectCount, latest)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_projection_counts DROP CONSTRAINT fixture_block_rebuild`)
	must(t, err)

	for range 2 {
		result, err := events.RebuildBrokerProjection(ctx)
		must(t, err)
		if result.InboxEvents != 4 || result.CountRows != 2 {
			t.Fatalf("rebuild did not reproduce published and consumed groups: %+v", result)
		}
	}
	checkProjection()
	if stale || projectCount != 3 || latest != 3 {
		t.Fatalf("successful rebuild did not replace stale history: stale=%v count=%d latest=%d", stale, projectCount, latest)
	}
	var matching, otherInbox, quarantine int64
	var otherCount int64
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM event_projection_inbox inbox JOIN event_relay_queue event
			ON (inbox.tenant_id,inbox.scope_kind,inbox.scope_id,inbox.sequence,inbox.event_id,inbox.event_type,inbox.schema_version,inbox.occurred_at)=
			(event.tenant_id,event.scope_kind,event.scope_id,event.stream_sequence,event.event_id,event.event_type,event.schema_version,event.occurred_at)
			WHERE inbox.consumer=$1 AND event.published_at IS NOT NULL),
		(SELECT count(*) FROM event_projection_inbox WHERE consumer='other-projection'),
		(SELECT event_count FROM event_projection_counts WHERE consumer='other-projection'),
		(SELECT count(*) FROM event_projection_quarantine
			WHERE (consumer,stream,cluster_id,topic_id,partition,offset_id,reason)=($1,$2,$3,$4,0,6,'invalid_key'))`,
		activityConsumer, source.Topic, source.ClusterID, source.TopicID).Scan(&matching, &otherInbox, &otherCount, &quarantine))
	if matching != 3 || otherInbox != 1 || otherCount != 7 || quarantine != 1 {
		t.Fatalf("rebuild changed published identity or unrelated data: matching=%d other=%d/%d quarantine=%d",
			matching, otherInbox, otherCount, quarantine)
	}
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 8}, nil)
	assertBrokerOffsetCheck(t, events, source, map[int32]int64{0: 9}, eventbusbiz.ErrBrokerOffsetAhead)
}
