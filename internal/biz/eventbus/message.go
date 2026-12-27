package eventbus

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// ProjectStreamTopic carries the facts and markers of all services in the order of a project.
	ProjectStreamTopic = "aster.project-stream.v1"
	// MaxMessageBytes limits the key, headers and payload together.
	MaxMessageBytes = 256 << 10

	messageTimeLayout  = "2006-01-02T15:04:05.000000Z"
	messageContentType = "application/protobuf"

	headerContentType = "content-type"
	headerSpecVersion = "ce_specversion"
	headerID          = "ce_id"
	headerSource      = "ce_source"
	headerType        = "ce_type"
	headerTime        = "ce_time"
	headerSubject     = "ce_subject"
	headerDataSchema  = "ce_dataschema"
	headerTenantID    = "ce_tenantid"
	headerSequence    = "ce_sequence"
	headerProjectID   = "ce_projectid"
	headerSpaceID     = "ce_spaceid"
	headerOriginID    = "ce_originid"
)

var (
	keySegment      = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,512}$`)
	messageID       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	messageSource   = regexp.MustCompile(`^urn:aster:([a-z][a-z0-9]*)$`)
	messageType     = regexp.MustCompile(`^io\.aster\.([a-z][a-z0-9]*)(?:\.[a-z][a-z0-9_]*)+\.v[1-9][0-9]*$`)
	messageSchema   = regexp.MustCompile(`^urn:aster:schema:([a-z][a-z0-9]*):[A-Z][A-Za-z0-9]*:(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}$`)
	domainTopic     = regexp.MustCompile(`^aster\.([a-z][a-z0-9]*)\.v[1-9][0-9]*$`)
	messageSequence = regexp.MustCompile(`^[1-9][0-9]*$`)
)

// The reasons for which the relay stops a stream at its first message.
var (
	ErrMessageMetadata = errors.New("invalid_metadata")
	ErrMessageHeaders  = errors.New("invalid_headers")
	ErrMessageKey      = errors.New("invalid_key")
	ErrMessagePayload  = errors.New("invalid_payload")
)

// Message is a fact with its CloudEvents attributes and Protobuf payload.
type Message struct {
	Destination string
	ID          string
	Source      string
	Type        string
	DataSchema  string
	Subject     string // aggregate type and ID
	TenantID    string
	ProjectID   string
	SpaceID     string
	OriginID    string // the domain message that a project copy was made from
	OccurredAt  time.Time
	// Sequence numbers the messages of an aggregate, or is the generation of a
	// marker. A writer leaves it at zero for domain messages and project copies.
	Sequence int64
	Payload  []byte
}

// Record is the stored and published form of a message without its trace headers.
type Record struct {
	Key     string
	Headers map[string]string
	Payload []byte
}

// Key selects the partition, and with it the order of the stream.
func (m Message) Key() string {
	if m.Destination == ProjectStreamTopic {
		return m.TenantID + "/" + m.ProjectID
	}
	return m.TenantID + "/" + m.Subject
}

// ValidateContent checks what a writer supplies before the sequence is assigned.
func (m Message) ValidateContent() error {
	if m.OccurredAt.Nanosecond()%1000 != 0 || m.OccurredAt.IsZero() ||
		m.OccurredAt.UTC().Year() < 1 || m.OccurredAt.UTC().Year() > 9999 {
		return fmt.Errorf("%w: occurrence time", ErrMessageMetadata)
	}
	return m.ValidateIdentity()
}

// ValidateIdentity checks the envelope before the audit supplies its timestamp.
func (m Message) ValidateIdentity() error {
	source := messageSource.FindStringSubmatch(m.Source)
	kind := messageType.FindStringSubmatch(m.Type)
	schema := messageSchema.FindStringSubmatch(m.DataSchema)
	if source == nil || kind == nil || schema == nil || kind[1] != source[1] || schema[1] != source[1] {
		return fmt.Errorf("%w: source, type and schema must name the same domain", ErrMessageMetadata)
	}
	if !messageID.MatchString(m.ID) || m.OriginID != "" && !messageID.MatchString(m.OriginID) {
		return fmt.Errorf("%w: message identity", ErrMessageMetadata)
	}
	aggregate, id, ok := strings.Cut(m.Subject, "/")
	if !ok || !keySegment.MatchString(aggregate) || !keySegment.MatchString(id) || !keySegment.MatchString(m.TenantID) ||
		m.ProjectID != "" && !keySegment.MatchString(m.ProjectID) || m.SpaceID != "" && !keySegment.MatchString(m.SpaceID) {
		return fmt.Errorf("%w: tenant, scope or subject", ErrMessageKey)
	}
	if m.Sequence < 0 {
		return fmt.Errorf("%w: sequence", ErrMessageMetadata)
	}
	if m.Destination == ProjectStreamTopic {
		if m.ProjectID == "" {
			return fmt.Errorf("%w: the project stream needs a project", ErrMessageKey)
		}
		return nil
	}
	if topic := domainTopic.FindStringSubmatch(m.Destination); topic == nil || topic[1] != source[1] || m.OriginID != "" {
		return fmt.Errorf("%w: a domain topic takes only messages of its own service", ErrMessageMetadata)
	}
	return nil
}

// Record encodes a message whose sequence has been assigned.
func (m Message) Record() (Record, error) {
	if err := m.ValidateContent(); err != nil {
		return Record{}, err
	}
	if m.Sequence == 0 {
		return Record{}, fmt.Errorf("%w: sequence", ErrMessageMetadata)
	}
	headers := map[string]string{
		headerContentType: messageContentType, headerSpecVersion: "1.0",
		headerID: m.ID, headerSource: m.Source, headerType: m.Type, headerDataSchema: m.DataSchema,
		headerTime: m.OccurredAt.UTC().Format(messageTimeLayout), headerSubject: m.Subject,
		headerTenantID: m.TenantID, headerSequence: strconv.FormatInt(m.Sequence, 10),
	}
	for name, value := range map[string]string{
		headerProjectID: m.ProjectID, headerSpaceID: m.SpaceID, headerOriginID: m.OriginID,
	} {
		if value != "" {
			headers[name] = value
		}
	}
	return Record{Key: m.Key(), Headers: headers, Payload: m.Payload}, nil
}

// ParseRecord reads a message and refuses a record that Message.Record would not have written.
func ParseRecord(destination string, record Record) (Message, error) {
	header := record.Headers
	at, timeErr := time.Parse(messageTimeLayout, header[headerTime])
	sequence, sequenceErr := strconv.ParseInt(header[headerSequence], 10, 64)
	if timeErr != nil || sequenceErr != nil || !messageSequence.MatchString(header[headerSequence]) {
		return Message{}, fmt.Errorf("%w: time or sequence", ErrMessageHeaders)
	}
	message := Message{
		Destination: destination, ID: header[headerID], Source: header[headerSource], Type: header[headerType],
		DataSchema: header[headerDataSchema], Subject: header[headerSubject], TenantID: header[headerTenantID],
		ProjectID: header[headerProjectID], SpaceID: header[headerSpaceID], OriginID: header[headerOriginID],
		OccurredAt: at, Sequence: sequence, Payload: record.Payload,
	}
	want, err := message.Record()
	if err != nil {
		return Message{}, err
	}
	if !maps.Equal(want.Headers, header) {
		return Message{}, fmt.Errorf("%w: unexpected, empty or altered attribute", ErrMessageHeaders)
	}
	if want.Key != record.Key {
		return Message{}, fmt.Errorf("%w: key does not match the attributes", ErrMessageKey)
	}
	if record.Size() > MaxMessageBytes {
		return Message{}, fmt.Errorf("%w: message is too large", ErrMessagePayload)
	}
	return message, nil
}

// Size counts the key, headers and payload. Trace headers are added by the caller.
func (r Record) Size() int {
	size := len(r.Key) + len(r.Payload)
	for name, value := range r.Headers {
		size += len(name) + len(value)
	}
	return size
}

// Digest identifies the content across retries and copies. Each part has its
// length in front, so that moving bytes between parts changes the digest.
func (r Record) Digest() [sha256.Size]byte {
	hash := sha256.New()
	write := func(part string) {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		hash.Write(length[:])
		hash.Write([]byte(part))
	}
	write(r.Key)
	for _, name := range slices.Sorted(maps.Keys(r.Headers)) {
		write(name)
		write(r.Headers[name])
	}
	write(string(r.Payload))
	return [sha256.Size]byte(hash.Sum(nil))
}
