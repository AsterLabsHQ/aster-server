package outbox_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func inboxPartition(topic string) eventbusbiz.MessagePartition {
	return eventbusbiz.MessagePartition{
		Consumer: "test-projection",
		Source:   eventbusbiz.BrokerSource{ClusterID: "cluster", TopicID: uuid.NewString(), Topic: topic, GroupID: "test-group"},
	}
}

func receivedMessage(t *testing.T, p eventbusbiz.MessagePartition, offset int64, message eventbusbiz.Message) eventbusbiz.ReceivedMessage {
	t.Helper()
	record, err := message.Record()
	must(t, err)
	r := eventbusbiz.ReceivedMessage{MessagePartition: p, Offset: offset, Key: []byte(record.Key), Value: record.Payload}
	for key, value := range record.Headers {
		r.Headers = append(r.Headers, eventbusbiz.RawHeader{Key: key, Value: []byte(value)})
	}
	return r
}

func checkInboxPosition(t *testing.T, ctx context.Context, inbox eventbusbiz.MessageInbox, p eventbusbiz.MessagePartition, next int64, paused bool) {
	t.Helper()
	got, err := inbox.Position(ctx, p)
	must(t, err)
	if got.NextOffset != next || got.Paused != paused {
		t.Fatalf("partition %d position = %+v, want offset %d, paused %t", p.Partition, got, next, paused)
	}
}

func TestProjectInboxOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	var positions []int64
	inbox := outbox.NewMessageInbox(db, func(_ context.Context, _ *sql.Tx, _ eventbusbiz.Message, seq int64) error {
		positions = append(positions, seq)
		return nil
	})
	p := inboxPartition(eventbusbiz.ProjectStreamTopic)
	first := projectCopy(domainMessage("a"))
	first.Sequence = 1
	// Two producers can even use the same ID. Both facts have source sequence 1.
	second := first
	second.Source, second.Type = "urn:aster:planning", "io.aster.planning.updated.v1"
	second.DataSchema = "urn:aster:schema:planning:PlanUpdatedV1:1.0.0"
	r := receivedMessage(t, p, 0, first)
	must(t, inbox.Apply(ctx, r))
	must(t, inbox.Apply(ctx, receivedMessage(t, p, 1, second)))
	r.Offset = 2
	r.Headers = append(r.Headers, eventbusbiz.RawHeader{Key: "tracestate", Value: []byte("tenant=retry")})
	must(t, inbox.Apply(ctx, r))
	r.Value = []byte("changed")
	must(t, inbox.Apply(ctx, r)) // already committed offset
	r.Offset++
	err := inbox.Apply(ctx, r)
	if !errors.Is(err, eventbusbiz.ErrMessageIdentity) {
		t.Fatalf("identity conflict = %v", err)
	}
	paused, err := inbox.Fail(ctx, r, err)
	must(t, err)
	if !paused || !slices.Equal(positions, []int64{1, 2}) {
		t.Fatalf("paused = %t, handler positions = %v", paused, positions)
	}
	checkInboxPosition(t, ctx, inbox, p, 3, true)
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM message_inbox
		WHERE source_sequence=1 AND project_id=$1 AND project_seq IN (1,2)`, first.ProjectID).Scan(&count))
	if count != 2 {
		t.Fatalf("project receipts = %d", count)
	}
}

func TestDomainInboxOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	var calls atomic.Int32
	inbox := outbox.NewMessageInbox(db, func(_ context.Context, _ *sql.Tx, _ eventbusbiz.Message, seq int64) error {
		if seq != 0 {
			return errors.New("domain message got a project sequence")
		}
		calls.Add(1)
		return nil
	})
	first := domainMessage("a")
	first.Sequence = 1
	p := inboxPartition(first.Destination)
	// Separate offsets force the concurrent deliveries to contend on the first
	// message of the stream, without serializing on a single partition lock.
	done := make(chan error, 2)
	for partition := range int32(2) {
		r := receivedMessage(t, p, 0, first)
		r.Partition = partition
		go func() { done <- inbox.Apply(ctx, r) }()
	}
	for range 2 {
		must(t, <-done)
	}
	for partition := range int32(2) {
		other := p
		other.Partition = partition
		checkInboxPosition(t, ctx, inbox, other, 1, false)
	}
	if calls.Load() != 1 {
		t.Fatalf("first handler calls = %d", calls.Load())
	}
	_, err := db.ExecContext(ctx, `DELETE FROM message_inbox WHERE consumer=$1`, p.Consumer)
	must(t, err)
	next := domainMessage("a")
	next.Sequence = 3
	if err := inbox.Apply(ctx, receivedMessage(t, p, 1, next)); !errors.Is(err, eventbusbiz.ErrMessageSequence) {
		t.Fatalf("sequence gap = %v", err)
	}
	next.Sequence = 2
	if err := inbox.Apply(ctx, receivedMessage(t, p, 2, next)); !errors.Is(err, eventbusbiz.ErrMessageOffset) {
		t.Fatalf("offset gap = %v", err)
	}
	checkInboxPosition(t, ctx, inbox, p, 1, false)
	must(t, inbox.Apply(ctx, receivedMessage(t, p, 1, next)))
	checkInboxPosition(t, ctx, inbox, p, 2, false)
	var seq int64
	must(t, db.QueryRowContext(ctx, `SELECT source_sequence FROM message_inbox
		WHERE project_id IS NULL AND project_seq IS NULL`).Scan(&seq))
	if seq != 2 || calls.Load() != 2 {
		t.Fatalf("after cleanup sequence = %d, handler calls = %d", seq, calls.Load())
	}
}

func TestMessageQuarantineOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	_, err := db.ExecContext(ctx, `CREATE TABLE test_projection (id uuid PRIMARY KEY)`)
	must(t, err)
	retry := fmt.Errorf("%w: dependency pending", eventbusbiz.ErrMessageHandler)
	var repaired bool
	handler := func(ctx context.Context, tx *sql.Tx, m eventbusbiz.Message, _ int64) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO test_projection VALUES ($1)`, m.ID); err != nil {
			return err
		}
		if !repaired {
			m.Payload[0] = 'x'
			return retry
		}
		return nil
	}
	inbox := outbox.NewMessageInbox(db, handler)
	message := domainMessage("a")
	message.Sequence = 1
	p := inboxPartition(message.Destination)
	r := receivedMessage(t, p, 0, message)
	if paused, err := inbox.Fail(ctx, r, driver.ErrBadConn); paused || !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("connection failure paused = %t, error = %v", paused, err)
	}
	for attempt := 1; attempt <= 5; attempt++ {
		err := inbox.Apply(ctx, r)
		if string(r.Value) != "a" {
			t.Fatal("handler modified the original Kafka value")
		}
		if !errors.Is(err, retry) {
			t.Fatalf("attempt %d error = %v", attempt, err)
		}
		paused, err := inbox.Fail(ctx, r, err)
		must(t, err)
		if paused != (attempt == 5) {
			t.Fatalf("attempt %d paused = %t", attempt, paused)
		}
	}
	inbox = outbox.NewMessageInbox(db, handler)
	checkInboxPosition(t, ctx, inbox, p, 0, true)
	if err := inbox.Apply(ctx, r); !errors.Is(err, eventbusbiz.ErrMessagePaused) {
		t.Fatalf("ordinary retry of paused record = %v", err)
	}
	if err := inbox.Release(ctx, r); !errors.Is(err, retry) {
		t.Fatalf("release before repair = %v", err)
	}
	var effects int
	must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM test_projection)
		+ (SELECT count(*) FROM message_inbox)
		+ (SELECT count(*) FROM message_inbox_streams WHERE last_sequence>0)`).Scan(&effects))
	if effects != 0 {
		t.Fatalf("rolled back handler left %d effects", effects)
	}
	repaired = true
	changed := r
	changed.Headers = append(slices.Clone(r.Headers), eventbusbiz.RawHeader{Key: "tracestate", Value: []byte("tenant=changed")})
	if err := inbox.Release(ctx, changed); !errors.Is(err, eventbusbiz.ErrMessageOriginal) {
		t.Fatalf("release with changed trace header = %v", err)
	}
	checkInboxPosition(t, ctx, inbox, p, 0, true)
	_, err = db.ExecContext(ctx, `UPDATE message_quarantine SET failed_at=now()-interval '2 minutes'`)
	must(t, err)
	service := outbox.NewService(platformdb.NewTxManager(db))
	snapshot, err := service.EventBacklogSnapshot(ctx)
	must(t, err)
	if snapshot.InboxQuarantine.Count != 1 || snapshot.InboxQuarantine.OldestAgeSeconds < 119 {
		t.Fatalf("paused backlog = %+v", snapshot.InboxQuarantine)
	}
	must(t, inbox.Release(ctx, r))
	checkInboxPosition(t, ctx, inbox, p, 1, false)
	var released bool
	headers, digest := r.Raw()
	must(t, db.QueryRowContext(ctx, `SELECT failures=5 AND NOT paused AND released_at IS NOT NULL
		AND raw_key=$1 AND raw_value=$2 AND EXISTS (SELECT 1 FROM test_projection WHERE id=$3)
		AND raw_headers=$4 AND digest=$5
		FROM message_quarantine`, r.Key, r.Value, message.ID, headers, digest[:]).Scan(&released))
	if !released {
		t.Fatal("release did not preserve the original and commit the projection")
	}
	snapshot, err = service.EventBacklogSnapshot(ctx)
	must(t, err)
	if snapshot.InboxQuarantine.Count != 0 || snapshot.InboxQuarantine.OldestAgeSeconds != 0 {
		t.Fatalf("released backlog = %+v", snapshot.InboxQuarantine)
	}
}

func TestMessagePartitionValidation(t *testing.T) {
	ctx := t.Context()
	p := inboxPartition("aster.workitem.v1")
	inbox := outbox.NewMessageInbox(nil, nil)
	if _, err := inbox.Position(ctx, p); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("Position(nil) = %v, want ErrNilDB", err)
	}
	for _, mutate := range []func(*eventbusbiz.MessagePartition){
		func(p *eventbusbiz.MessagePartition) { p.Partition = -1 },
		func(p *eventbusbiz.MessagePartition) { p.Consumer = ".." },
		func(p *eventbusbiz.MessagePartition) { p.Source.ClusterID = "" },
		func(p *eventbusbiz.MessagePartition) { p.Source.TopicID = uuid.Nil.String() },
		func(p *eventbusbiz.MessagePartition) { p.Source.Topic = "." },
		func(p *eventbusbiz.MessagePartition) { p.Source.GroupID = "invalid\ngroup" },
	} {
		invalid := p
		mutate(&invalid)
		if _, err := inbox.Position(ctx, invalid); err == nil || errors.Is(err, platformdb.ErrNilDB) {
			t.Errorf("invalid partition reached the database: %+v", invalid)
		}
	}
	for _, offset := range []int64{-1, math.MaxInt64} {
		if err := inbox.Apply(ctx, eventbusbiz.ReceivedMessage{MessagePartition: p, Offset: offset}); !errors.Is(err, eventbusbiz.ErrMessageOffset) {
			t.Errorf("invalid offset %d: %v", offset, err)
		}
	}
}

func TestMessageOffsetsBySourceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	inbox := outbox.NewMessageInbox(db, func(context.Context, *sql.Tx, eventbusbiz.Message, int64) error {
		return nil
	})
	message := domainMessage("a")
	message.Sequence = 1
	p := inboxPartition(message.Destination)
	must(t, inbox.Apply(ctx, receivedMessage(t, p, 0, message)))
	checkInboxPosition(t, ctx, inbox, p, 1, false)
	for _, mutate := range []func(*eventbusbiz.MessagePartition){
		func(p *eventbusbiz.MessagePartition) { p.Consumer = "other-consumer" },
		func(p *eventbusbiz.MessagePartition) { p.Source.ClusterID = "other-cluster" },
		func(p *eventbusbiz.MessagePartition) { p.Source.TopicID = uuid.NewString() },
		func(p *eventbusbiz.MessagePartition) { p.Source.GroupID = "other-group" },
		func(p *eventbusbiz.MessagePartition) { p.Partition++ },
	} {
		other := p
		mutate(&other)
		checkInboxPosition(t, ctx, inbox, other, 0, false)
	}
}
