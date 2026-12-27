package outbox

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// MessageHandler writes only through tx. projectSeq is zero on a domain topic.
// Return ErrMessageHandler for a retryable record failure. Unclassified errors
// are infrastructure failures and do not count towards quarantine.
type MessageHandler func(ctx context.Context, tx *sql.Tx, message eventbusbiz.Message, projectSeq int64) error

type MessageInbox struct {
	tx     *platformdb.TxManager
	handle MessageHandler
}

var _ eventbusbiz.MessageInbox = (*MessageInbox)(nil)

func NewMessageInbox(db *sql.DB, handler MessageHandler) *MessageInbox {
	return &MessageInbox{tx: platformdb.NewTxManager(db), handle: handler}
}

func partitionKey(p eventbusbiz.MessagePartition) ([]any, error) {
	if p.Partition < 0 || !validBrokerStream(p.Consumer) || p.Consumer == brokerEventProjection {
		return nil, errors.New("invalid message partition")
	}
	if err := validateBrokerSource(p.Source); err != nil {
		return nil, err
	}
	return []any{p.Consumer, p.Source.ClusterID, p.Source.TopicID, p.Source.GroupID, p.Partition}, nil
}

const partitionMatch = `WHERE (consumer,cluster_id,topic_id,group_id,partition)=($1,$2,$3,$4,$5)`

func (s *MessageInbox) Position(ctx context.Context, p eventbusbiz.MessagePartition) (eventbusbiz.MessagePosition, error) {
	var pos eventbusbiz.MessagePosition
	key, err := partitionKey(p)
	if err != nil {
		return pos, err
	}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT next_offset FROM event_projection_partition_offsets `+partitionMatch+`),0),
			EXISTS (SELECT 1 FROM event_projection_quarantine_v2 `+partitionMatch+` AND paused)`, key...).Scan(&pos.NextOffset, &pos.Paused)
	})
	return pos, err
}

// Both failure recording and delivery lock the same row. A late failure
// from a previous assignment cannot pause a record already applied.
func (s *MessageInbox) atOffset(ctx context.Context, r eventbusbiz.ReceivedMessage, fn func(*sql.Tx, []any) error) error {
	key, err := partitionKey(r.MessagePartition)
	if err != nil {
		return err
	}
	if r.Offset < 0 || r.Offset == math.MaxInt64 {
		return eventbusbiz.ErrMessageOffset
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO event_projection_partition_offsets
			(consumer,cluster_id,topic_id,group_id,partition,next_offset) VALUES ($1,$2,$3,$4,$5,0)
			ON CONFLICT DO NOTHING`, key...); err != nil {
			return err
		}
		var next int64
		if err := tx.QueryRowContext(ctx, `SELECT next_offset FROM event_projection_partition_offsets `+partitionMatch+` FOR UPDATE`, key...).Scan(&next); err != nil {
			return err
		}
		if r.Offset < next {
			return nil
		}
		if r.Offset > next {
			return fmt.Errorf("%w: got %d, want %d", eventbusbiz.ErrMessageOffset, r.Offset, next)
		}
		return fn(tx, append(key, r.Offset))
	})
}

func (s *MessageInbox) Apply(ctx context.Context, r eventbusbiz.ReceivedMessage) error {
	return s.apply(ctx, r, false)
}

func (s *MessageInbox) Release(ctx context.Context, r eventbusbiz.ReceivedMessage) error {
	return s.apply(ctx, r, true)
}

func (s *MessageInbox) apply(ctx context.Context, r eventbusbiz.ReceivedMessage, release bool) error {
	return s.atOffset(ctx, r, func(tx *sql.Tx, key []any) error {
		var paused bool
		var original []byte
		var topic string
		err := tx.QueryRowContext(ctx, `SELECT paused,digest,topic FROM event_projection_quarantine_v2 `+partitionMatch+` AND offset_id=$6`, key...).Scan(&paused, &original, &topic)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if paused && !release {
			return eventbusbiz.ErrMessagePaused
		}
		if release && !paused {
			return eventbusbiz.ErrMessageOriginal
		}
		if original != nil {
			_, digest := r.Raw()
			if topic != r.Source.Topic || !bytes.Equal(original, digest[:]) {
				return eventbusbiz.ErrMessageOriginal
			}
		}
		if err := s.project(ctx, tx, r); err != nil {
			return err
		}
		if original != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE event_projection_quarantine_v2 SET paused=false,released_at=statement_timestamp() `+partitionMatch+` AND offset_id=$6`, key...); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE event_projection_partition_offsets SET next_offset=$6::bigint+1,updated_at=statement_timestamp() `+partitionMatch, key...)
		return err
	})
}

func (s *MessageInbox) project(ctx context.Context, tx *sql.Tx, r eventbusbiz.ReceivedMessage) error {
	m, digest, err := r.Parse()
	if err != nil {
		return err
	}
	// A conflicting copy can have another partition key. Serialize first sight
	// of the identity even when neither the partition nor the stream is shared.
	identity := []any{r.Consumer, m.TenantID, m.Source, m.ID}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		jsonb_build_array('event_projection_inbox_v2',$1::text,$2::text,$3::text,$4::text)::text,0))`, identity...); err != nil {
		return err
	}
	var stored []byte
	err = tx.QueryRowContext(ctx, `SELECT digest FROM event_projection_inbox_v2
		WHERE (consumer,tenant_id,source,event_id)=($1,$2,$3,$4)`, identity...).Scan(&stored)
	if err == nil {
		if !bytes.Equal(stored, digest[:]) {
			return eventbusbiz.ErrMessageIdentity
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	kind, stream := m.Stream()
	key := []any{r.Consumer, m.TenantID, kind, stream}
	if _, err := tx.ExecContext(ctx, `INSERT INTO event_projection_streams_v2
		(consumer,tenant_id,stream_kind,stream_key) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, key...); err != nil {
		return err
	}
	var last int64
	if err := tx.QueryRowContext(ctx, `SELECT last_sequence FROM event_projection_streams_v2
		WHERE (consumer,tenant_id,stream_kind,stream_key)=($1,$2,$3,$4) FOR UPDATE`, key...).Scan(&last); err != nil {
		return err
	}
	projectSeq, err := m.ProjectSequence(last)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE event_projection_streams_v2 SET last_sequence=last_sequence+1
		WHERE (consumer,tenant_id,stream_kind,stream_key)=($1,$2,$3,$4)`, key...); err != nil {
		return err
	}
	if s.handle == nil {
		return errors.New("missing projection handler")
	}
	// Keep the original bytes intact for failure recording.
	m.Payload = bytes.Clone(m.Payload)
	if err := s.handle(ctx, tx, m, projectSeq); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO event_projection_inbox_v2
		(consumer,tenant_id,source,event_id,digest,source_sequence,project_id,project_seq)
		VALUES ($1,$2,$3,$4,$5,$6,CASE WHEN $8::bigint>0 THEN $7::text END,NULLIF($8::bigint,0))`,
		r.Consumer, m.TenantID, m.Source, m.ID, digest[:], m.Sequence, m.ProjectID, projectSeq)
	return err
}

// Fail runs after rollback. Preserve the first failure time and original bytes.
func (s *MessageInbox) Fail(ctx context.Context, r eventbusbiz.ReceivedMessage, cause error) (bool, error) {
	reason, definite := eventbusbiz.MessageFailure(cause)
	if reason == "" {
		return false, cause
	}
	headers, digest := r.Raw()
	var paused bool
	err := s.atOffset(ctx, r, func(tx *sql.Tx, key []any) error {
		args := append(key, r.Source.Topic, reason, r.Key, headers, r.Value, digest[:], definite)
		err := tx.QueryRowContext(ctx, `INSERT INTO event_projection_quarantine_v2 AS q
			(consumer,cluster_id,topic_id,group_id,partition,offset_id,topic,reason,raw_key,raw_headers,raw_value,digest,paused,failures)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,1)
			ON CONFLICT (consumer,cluster_id,topic_id,group_id,partition,offset_id)
			DO UPDATE SET failures=q.failures+1,reason=excluded.reason,
			paused=q.paused OR excluded.paused OR q.failures+1>=5
			WHERE q.digest=excluded.digest AND q.topic=excluded.topic
			RETURNING paused`, args...).Scan(&paused)
		if errors.Is(err, sql.ErrNoRows) {
			return eventbusbiz.ErrMessageOriginal
		}
		return err
	})
	return paused && err == nil, err
}
