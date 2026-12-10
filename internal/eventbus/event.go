package eventbus

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ones.local/backend/internal/platform/validate"
)

const (
	ProjectScope = "project"
	SpaceScope   = "space"
)

var eventType = validate.ConfigIdentifierPattern

// ErrBrokerEventConflict identifies contradictory immutable event metadata.
var ErrBrokerEventConflict = errors.New("broker event identity conflict")

// ErrBrokerEventOutsideHistory means the event is absent from the authoritative database history.
var ErrBrokerEventOutsideHistory = errors.New("broker event outside database history")

var ErrBrokerOffsetAhead = errors.New("broker offset ahead of PostgreSQL projection")

// BrokerSource identifies a Kafka topic instance and the group consuming it.
type BrokerSource struct {
	ClusterID string
	TopicID   string
	Topic     string
	GroupID   string
}

type BrokerRecord struct {
	Source           BrokerSource
	Partition        int32
	Offset           int64
	Event            Event
	QuarantineReason string
}

type BrokerOffsetAheadError struct {
	Partition int32
	Committed int64
	Durable   *int64
}

func (err *BrokerOffsetAheadError) Error() string {
	if err.Durable == nil {
		return fmt.Sprintf("%s: partition %d committed %d with no durable checkpoint", ErrBrokerOffsetAhead, err.Partition, err.Committed)
	}
	return fmt.Sprintf("%s: partition %d committed %d durable %d", ErrBrokerOffsetAhead, err.Partition, err.Committed, *err.Durable)
}

func (err *BrokerOffsetAheadError) Unwrap() error { return ErrBrokerOffsetAhead }

// Event describes an already committed fact. Resource data and customer
// payloads stay in the owning domain and its authorized APIs.
type Event struct {
	EventID       string    `json:"event_id"`
	TenantID      string    `json:"tenant_id"`
	ScopeKind     string    `json:"scope_kind"`
	ScopeID       string    `json:"scope_id"`
	Type          string    `json:"type"`
	SchemaVersion int       `json:"schema_version"`
	Sequence      int64     `json:"sequence"`
	OccurredAt    time.Time `json:"occurred_at"`
}

func (event Event) Key() string {
	return url.PathEscape(event.TenantID) + "/" + event.ScopeKind + "/" + url.PathEscape(event.ScopeID)
}

func (event Event) Validate() error {
	if !validID(event.EventID) || !validID(event.TenantID) ||
		!validID(event.ScopeID) || !eventType.MatchString(event.Type) {
		return errors.New("event identity or type is invalid")
	}
	if event.ScopeKind != ProjectScope && event.ScopeKind != SpaceScope {
		return errors.New("event scope is invalid")
	}
	if event.Sequence < 1 || event.SchemaVersion < 1 || event.SchemaVersion > math.MaxInt32 {
		return errors.New("event sequence or version is invalid")
	}
	if event.OccurredAt.IsZero() || event.OccurredAt.Nanosecond()%1000 != 0 ||
		event.OccurredAt.Year() < 1 || event.OccurredAt.Year() > 9999 {
		return errors.New("event occurrence time is invalid")
	}
	return nil
}

func validID(id string) bool {
	return len(id) <= 512 && utf8.ValidString(id) && strings.TrimSpace(id) != "" &&
		strings.IndexFunc(id, unicode.IsControl) < 0
}
