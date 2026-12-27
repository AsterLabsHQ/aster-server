package outbox_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func domainMessage(item string) eventbusbiz.Message {
	return eventbusbiz.Message{
		Destination: "aster.workitem.v1", ID: uuid.NewString(), Source: "urn:aster:workitem",
		Type: "io.aster.workitem.updated.v1", DataSchema: "urn:aster:schema:workitem:WorkItemUpdatedV1:1.0.0",
		Subject: "work_item/" + item, TenantID: "tenant-message", ProjectID: "project-message",
		OccurredAt: time.Now().UTC().Truncate(time.Microsecond), Payload: []byte(item),
	}
}

func projectCopy(origin eventbusbiz.Message) eventbusbiz.Message {
	message := origin
	message.Destination, message.OriginID, message.ID = eventbusbiz.ProjectStreamTopic, origin.ID, uuid.NewString()
	return message
}

func commitMessages(ctx context.Context, db *sql.DB, messages ...eventbusbiz.Message) error {
	tx, err := platformdb.BeginManaged(ctx, db, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, message := range messages {
		if err := outbox.AppendMessageTx(tx.Tx, message); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// storedMessages lists the queue of a destination as key, place, sequence and payload.
func storedMessages(t *testing.T, ctx context.Context, db *sql.DB, destination string) []string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT q.partition_key, q.stream_sequence, o.headers, o.payload, o.digest
		FROM event_relay_queue_v2 q JOIN event_outbox_v2 o USING (tenant_id, source, destination, partition_key, event_id)
		WHERE q.destination = $1 ORDER BY q.partition_key COLLATE "C", q.stream_sequence`, destination)
	must(t, err)
	defer rows.Close()
	var found []string
	for rows.Next() {
		var record eventbusbiz.Record
		var place int64
		var headers, digest []byte
		must(t, rows.Scan(&record.Key, &place, &headers, &record.Payload, &digest))
		must(t, json.Unmarshal(headers, &record.Headers))
		message, err := eventbusbiz.ParseRecord(destination, record)
		must(t, err)
		if want := record.Digest(); string(digest) != string(want[:]) {
			t.Fatalf("stored digest of %s differs from its content", message.ID)
		}
		found = append(found, fmt.Sprintf("%s %d %d %s", record.Key, place, message.Sequence, record.Payload))
	}
	must(t, rows.Err())
	return found
}

func TestMessagesFollowCommitOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	first, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer first.Rollback()
	late := domainMessage("a")
	late.Payload = []byte("late")
	must(t, outbox.AppendMessageTx(first.Tx, late))
	must(t, outbox.AppendMessageTx(first.Tx, projectCopy(late)))
	var staged int
	must(t, first.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox_v2`).Scan(&staged))
	if staged != 0 {
		t.Fatal("a message was written before the end of its transaction")
	}

	a, b, again := domainMessage("a"), domainMessage("b"), domainMessage("a")
	again.Payload = nil
	marker := domainMessage("rule")
	marker.Destination, marker.Sequence, marker.Payload = eventbusbiz.ProjectStreamTopic, 42, []byte("marker")
	must(t, commitMessages(ctx, db, a, projectCopy(a), b, marker, again, projectCopy(b), projectCopy(again)))
	must(t, first.Commit())

	want := []string{
		"tenant-message/work_item/a 1 1 a", "tenant-message/work_item/a 2 2 ", "tenant-message/work_item/a 3 3 late",
		"tenant-message/work_item/b 1 1 b",
	}
	if got := storedMessages(t, ctx, db, "aster.workitem.v1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("domain messages = %q", got)
	}
	want = []string{
		"tenant-message/project-message 1 1 a", "tenant-message/project-message 2 42 marker",
		"tenant-message/project-message 3 1 b", "tenant-message/project-message 4 2 ", "tenant-message/project-message 5 3 late",
	}
	if got := storedMessages(t, ctx, db, eventbusbiz.ProjectStreamTopic); !reflect.DeepEqual(got, want) {
		t.Fatalf("project messages = %q", got)
	}
}

func TestRefusedMessagesLeaveNothingOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	valid := domainMessage("a")
	numbered := domainMessage("a")
	numbered.Sequence = 3
	unnumbered := domainMessage("rule")
	unnumbered.Destination = eventbusbiz.ProjectStreamTopic
	// The content alone fits. The trace header of the relay does not.
	large := domainMessage("a")
	large.Payload = make([]byte, eventbusbiz.MaxMessageBytes-700)
	numberedLarge := large
	numberedLarge.Sequence = 1
	record, err := numberedLarge.Record()
	must(t, err)
	large.Payload = make([]byte, len(large.Payload)+eventbusbiz.MaxMessageBytes-record.Size())
	for name, test := range map[string]struct {
		message eventbusbiz.Message
		want    error
	}{
		"domain message with a sequence": {numbered, eventbusbiz.ErrMessageMetadata},
		"marker without a generation":    {unnumbered, eventbusbiz.ErrMessageMetadata},
		"copy without its origin":        {projectCopy(domainMessage("a")), eventbusbiz.ErrMessageMetadata},
		"too large":                      {large, eventbusbiz.ErrMessagePayload},
	} {
		if err := commitMessages(ctx, db, valid, test.message); !errors.Is(err, test.want) {
			t.Fatalf("%s: error = %v, want %v", name, err, test.want)
		}
	}
	rolledBack, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	must(t, outbox.AppendMessageTx(rolledBack.Tx, valid))
	must(t, rolledBack.Rollback())
	var rows int
	must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM event_outbox_v2) + (SELECT count(*) FROM event_relay_queue_v2)
		+ (SELECT count(*) FROM event_relay_streams_v2)`).Scan(&rows))
	if rows != 0 {
		t.Fatalf("refused messages left %d rows", rows)
	}
	must(t, commitMessages(ctx, db, valid))
	if got := storedMessages(t, ctx, db, "aster.workitem.v1"); len(got) != 1 || got[0] != "tenant-message/work_item/a 1 1 a" {
		t.Fatalf("messages after refusals = %q", got)
	}
}

func TestSavepointRollbackDropsMessagesOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	tx, err := platformdb.BeginManaged(ctx, db, nil)
	must(t, err)
	defer tx.Rollback()
	appendAs := func(payload string) {
		message := domainMessage("a")
		message.Payload = []byte(payload)
		must(t, outbox.AppendMessageTx(tx.Tx, message))
	}
	appendAs("before")
	must(t, platformdb.WithSavepoint(ctx, tx.Tx, func() error {
		must(t, platformdb.WithSavepoint(ctx, tx.Tx, func() error {
			appendAs("released, then rolled back")
			return nil
		}))
		return platformdb.ErrRollbackSavepoint
	}))
	appendAs("after")
	must(t, tx.Commit())
	want := []string{"tenant-message/work_item/a 1 1 before", "tenant-message/work_item/a 2 2 after"}
	if got := storedMessages(t, ctx, db, "aster.workitem.v1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("messages = %q", got)
	}
}

// Both transactions stage two streams, in opposite order.
func TestConcurrentMessagesDoNotDeadlockOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	const writers, rounds = 4, 15
	done := make(chan error, writers)
	for writer := range writers {
		go func() {
			var failure error
			for range rounds {
				a, b := domainMessage("a"), domainMessage("b")
				if writer%2 == 1 {
					a, b = b, a
				}
				failure = errors.Join(failure, commitMessages(ctx, db, a, b))
			}
			done <- failure
		}()
	}
	for range writers {
		must(t, <-done)
	}
	var streams, last, queued int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), min(last_sequence), (SELECT count(*) FROM event_relay_queue_v2)
		FROM event_relay_streams_v2`).Scan(&streams, &last, &queued))
	if streams != 2 || last != writers*rounds || queued != 2*writers*rounds {
		t.Fatalf("streams=%d last=%d queued=%d", streams, last, queued)
	}
}
