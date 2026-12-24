package outbox

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/eventbus"
)

const unboundBrokerTopicID = "00000000-0000-0000-0000-000000000000"

func validateBrokerSource(source eventbusbiz.BrokerSource) error {
	topicID, err := uuid.Parse(source.TopicID)
	if err != nil || topicID == uuid.Nil || topicID.String() != source.TopicID ||
		!validBrokerStream(source.ClusterID) || !validBrokerStream(source.Topic) ||
		len(source.GroupID) > 512 || !utf8.ValidString(source.GroupID) ||
		strings.TrimSpace(source.GroupID) == "" || strings.IndexFunc(source.GroupID, unicode.IsControl) >= 0 {
		return errors.New("invalid broker projection source")
	}
	return nil
}

// CheckBrokerOffsets compares the broker's sampled commits against durable
// PostgreSQL progress. Callers must sample the broker before reading PostgreSQL.
func (s *Service) CheckBrokerOffsets(ctx context.Context, source eventbusbiz.BrokerSource, committed map[int32]int64) error {
	return s.checkBrokerOffsets(ctx, brokerEventProjection, source, committed)
}

// CheckBrokerOffsets compares the broker's sampled commits against durable
// PostgreSQL progress for this consumer.
func (p *ConsumerProjector) CheckBrokerOffsets(ctx context.Context, source eventbusbiz.BrokerSource, committed map[int32]int64) error {
	if p == nil || p.service == nil {
		return platformdb.ErrNilDB
	}
	if p.consumer == "" {
		return errors.New("broker projection consumer name is required")
	}
	return p.service.checkBrokerOffsets(ctx, p.consumer, source, committed)
}

func (s *Service) checkBrokerOffsets(ctx context.Context, consumer string, source eventbusbiz.BrokerSource, committed map[int32]int64) error {
	if err := validateBrokerSource(source); err != nil {
		return err
	}
	partitions := make([]int32, 0, len(committed))
	offsets := make([]int64, 0, len(committed))
	for partition, offset := range committed {
		if offset < 0 {
			continue
		}
		if partition < 0 {
			return errors.New("invalid broker projection partition")
		}
		partitions = append(partitions, partition)
		offsets = append(offsets, offset)
	}
	if len(partitions) == 0 {
		return nil
	}
	conn, err := s.db()
	if err != nil {
		return err
	}

	var partition int32
	var brokerOffset int64
	var durable sql.NullInt64
	err = conn.QueryRowContext(ctx, `SELECT committed.partition, committed.next_offset, stored.next_offset
		FROM unnest($5::integer[], $6::bigint[]) AS committed(partition, next_offset)
		LEFT JOIN event_projection_partition_offsets stored
		ON (stored.consumer, stored.cluster_id, stored.topic_id, stored.group_id, stored.partition) =
			($1, $2, $3, $4, committed.partition)
		WHERE stored.next_offset IS NULL OR committed.next_offset > stored.next_offset
		ORDER BY committed.partition LIMIT 1`,
		consumer, source.ClusterID, source.TopicID, source.GroupID, partitions, offsets).
		Scan(&partition, &brokerOffset, &durable)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var durableOffset *int64
	if durable.Valid {
		durableOffset = &durable.Int64
	}
	return &eventbusbiz.BrokerOffsetAheadError{Partition: partition, Committed: brokerOffset, Durable: durableOffset}
}

// ApplyBrokerRecord advances an assigned partition only with its durable
// effect. The broker supplies records in order and can leave gaps in offsets.
func (s *Service) ApplyBrokerRecord(ctx context.Context, record eventbusbiz.BrokerRecord) (string, error) {
	return s.applyBrokerRecord(ctx, brokerEventProjection, record, projectBrokerEvent)
}

// ApplyBrokerRecord advances an assigned partition atomically with the consumer
// inbox and projection handler.
func (p *ConsumerProjector) ApplyBrokerRecord(ctx context.Context, record eventbusbiz.BrokerRecord) (string, error) {
	if p == nil || p.service == nil {
		return "", platformdb.ErrNilDB
	}
	if p.consumer == "" {
		return "", errors.New("broker projection consumer name is required")
	}
	return p.service.applyBrokerRecord(ctx, p.consumer, record, func(ctx context.Context, tx *sql.Tx, event eventbusbiz.Event) error {
		return projectConsumerEvent(ctx, tx, p.consumer, event, p.apply)
	})
}

func (s *Service) applyBrokerRecord(ctx context.Context, consumer string, record eventbusbiz.BrokerRecord,
	project func(context.Context, *sql.Tx, eventbusbiz.Event) error,
) (string, error) {
	if err := validateBrokerSource(record.Source); err != nil {
		return "", err
	}
	if record.Partition < 0 || record.Offset < 0 || record.Offset == math.MaxInt64 {
		return "", errors.New("invalid broker projection coordinates")
	}
	reason := record.QuarantineReason
	if reason == "" {
		if err := record.Event.Validate(); err != nil {
			return "", err
		}
	} else if !validBrokerQuarantineReason(reason) {
		return "", errors.New("invalid broker event quarantine reason")
	}
	if s == nil || s.tx == nil {
		return "", platformdb.ErrNilDB
	}

	var appliedReason string
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		key := []any{consumer, record.Source.ClusterID, record.Source.TopicID, record.Source.GroupID, record.Partition}
		_, err := tx.ExecContext(ctx, `INSERT INTO event_projection_partition_offsets
			(consumer, cluster_id, topic_id, group_id, partition, next_offset) VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT DO NOTHING`, append(key, record.Offset)...)
		if err != nil {
			return err
		}
		var nextOffset int64
		err = tx.QueryRowContext(ctx, `SELECT next_offset FROM event_projection_partition_offsets
			WHERE (consumer,cluster_id,topic_id,group_id,partition)=($1,$2,$3,$4,$5) FOR UPDATE`, key...).Scan(&nextOffset)
		if err != nil {
			return err
		}
		if record.Offset < nextOffset {
			return nil
		}

		outcome := reason
		if outcome == "" {
			err := project(ctx, tx, record.Event)
			switch {
			case errors.Is(err, eventbus.ErrBrokerEventOutsideHistory):
				outcome = "outside_history"
			case errors.Is(err, eventbus.ErrBrokerEventConflict):
				outcome = "identity_conflict"
			case err != nil:
				return err
			}
		}
		if outcome != "" {
			if err := quarantineConsumerRecord(ctx, tx, consumer, record.Source, record.Partition, record.Offset, outcome); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE event_projection_partition_offsets
			SET next_offset=$6, updated_at=statement_timestamp()
			WHERE (consumer,cluster_id,topic_id,group_id,partition)=($1,$2,$3,$4,$5)`, append(key, record.Offset+1)...)
		if err != nil {
			return err
		}
		appliedReason = outcome
		return nil
	})
	if err != nil {
		return "", err
	}
	return appliedReason, nil
}
