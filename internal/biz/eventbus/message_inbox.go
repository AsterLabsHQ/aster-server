package eventbus

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// BrokerSource identifies a Kafka topic instance and the group consuming it.
type BrokerSource struct {
	ClusterID string
	TopicID   string
	Topic     string
	GroupID   string
}

type MessagePartition struct {
	Consumer  string
	Source    BrokerSource
	Partition int32
}

var brokerStreamName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)

func validBrokerStream(name string) bool {
	return brokerStreamName.MatchString(name) && name != "." && name != ".."
}

// Validate checks the complete identity used to restore a consumer's offset.
func (p MessagePartition) Validate() error {
	if p.Partition < 0 || !validBrokerStream(p.Consumer) {
		return errors.New("invalid message partition")
	}
	source := p.Source
	topicID, err := uuid.Parse(source.TopicID)
	if err != nil || topicID == uuid.Nil || topicID.String() != source.TopicID ||
		!validBrokerStream(source.ClusterID) || !validBrokerStream(source.Topic) ||
		len(source.GroupID) > 512 || !utf8.ValidString(source.GroupID) ||
		strings.TrimSpace(source.GroupID) == "" || strings.IndexFunc(source.GroupID, unicode.IsControl) >= 0 {
		return errors.New("invalid consumer source")
	}
	return nil
}

type MessagePosition struct {
	NextOffset int64
	Paused     bool
}

type RawHeader struct {
	Key   string
	Value []byte
}

type ReceivedMessage struct {
	MessagePartition
	Offset     int64
	Key, Value []byte
	Headers    []RawHeader
}

// MessageInbox binds a message handler to its local transaction manager.
type MessageInbox interface {
	Position(context.Context, MessagePartition) (MessagePosition, error)
	Apply(context.Context, ReceivedMessage) error
	Release(context.Context, ReceivedMessage) error
	Fail(context.Context, ReceivedMessage, error) (paused bool, err error)
}

var (
	ErrBrokerOffsetAhead = errors.New("broker offset ahead of durable message offset")
	ErrMessageIdentity   = errors.New("identity_conflict")
	ErrMessageSequence   = errors.New("sequence_gap")
	ErrMessageMajor      = errors.New("unknown_major")
	ErrMessageMarker     = errors.New("unknown_marker")
	ErrMessageHandler    = errors.New("handler_failed")
	ErrMessageOffset     = errors.New("unexpected message offset")
	ErrMessagePaused     = errors.New("message partition paused")
	ErrMessageOriginal   = errors.New("quarantine original mismatch")
)

// MessageFailure returns a bounded reason suitable for storage. Infrastructure
// and position errors have no reason and never consume a record's retry budget.
func MessageFailure(err error) (reason string, definite bool) {
	for _, damage := range []error{ErrMessageMetadata, ErrMessageHeaders, ErrMessageKey, ErrMessagePayload, ErrMessageIdentity, ErrMessageSequence, ErrMessageMajor, ErrMessageMarker} {
		if errors.Is(err, damage) {
			return damage.Error(), true
		}
	}
	if errors.Is(err, ErrMessageHandler) {
		return ErrMessageHandler.Error(), false
	}
	return "", false
}

// Parse checks the complete wire size, then uses the publisher's canonical
// representation for identity comparisons across delivery attempts.
func (r ReceivedMessage) Parse() (Message, [sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	record := Record{Key: string(r.Key), Payload: r.Value, Headers: make(map[string]string)}
	size := len(r.Key) + len(r.Value)
	for _, h := range r.Headers {
		size += len(h.Key) + len(h.Value)
		if _, exists := record.Headers[h.Key]; exists {
			return Message{}, zero, ErrMessageHeaders
		}
		record.Headers[h.Key] = string(h.Value)
	}
	if size > MaxMessageBytes {
		return Message{}, zero, ErrMessagePayload
	}
	delete(record.Headers, "traceparent")
	delete(record.Headers, "tracestate")
	m, err := ParseRecord(r.Source.Topic, record)
	if err != nil {
		return Message{}, zero, err
	}
	if !strings.HasSuffix(m.Type, ".v1") || !strings.HasSuffix(m.Destination, ".v1") {
		return Message{}, zero, ErrMessageMajor
	}
	// No control marker types have been registered yet.
	if m.Destination == ProjectStreamTopic && m.OriginID == "" {
		return Message{}, zero, ErrMessageMarker
	}
	return m, record.Digest(), nil
}

// Stream separates domain aggregates by source. Project copies share a
// single local sequence even when their source sequences coincide.
func (m Message) Stream() (kind, key string) {
	if m.Destination == ProjectStreamTopic {
		return "project", m.ProjectID
	}
	return "domain", fmt.Sprintf("%d:%s%d:%s", len(m.Source), m.Source, len(m.Subject), m.Subject)
}

// ProjectSequence checks domain continuity and returns zero for a domain
// receipt. A project copy keeps its source sequence alongside the local one.
func (m Message) ProjectSequence(last int64) (int64, error) {
	if last == math.MaxInt64 {
		return 0, ErrMessageSequence
	}
	if m.Destination == ProjectStreamTopic {
		return last + 1, nil
	}
	if m.Sequence != last+1 {
		return 0, ErrMessageSequence
	}
	return 0, nil
}

// Raw encodes ordered headers without a UTF-8 conversion. A zero length
// prefix denotes null, one denotes empty, and n+1 denotes n bytes.
func (r ReceivedMessage) Raw() (headers []byte, digest [sha256.Size]byte) {
	part := func(dst, b []byte) []byte {
		if b == nil {
			return binary.BigEndian.AppendUint64(dst, 0)
		}
		return append(binary.BigEndian.AppendUint64(dst, uint64(len(b))+1), b...)
	}
	headers = []byte{}
	for _, h := range r.Headers {
		headers = part(headers, []byte(h.Key))
		headers = part(headers, h.Value)
	}
	raw := part(nil, r.Key)
	raw = part(raw, headers)
	return headers, sha256.Sum256(part(raw, r.Value))
}
