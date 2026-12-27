package eventbus

import (
	"context"
	"crypto/sha256"
	"time"
)

// PublishTimeout must be shorter than the queue lease. The relay retries
// uncertain publishes with the same message identity.
const PublishTimeout = 8 * time.Second

type MessageLease struct {
	Destination    string
	TenantID       string
	Source         string
	PartitionKey   string
	StreamSequence int64
	EventID        string
	Record         Record
	Digest         [sha256.Size]byte
	Token          string
	Attempt        int
	TraceParent    string
	TraceState     string
}

func (l MessageLease) Validate() error {
	message, err := ParseRecord(l.Destination, l.Record)
	if err != nil {
		return err
	}
	if message.ID != l.EventID || message.TenantID != l.TenantID || message.Source != l.Source {
		return ErrMessageMetadata
	}
	if l.Record.Key != l.PartitionKey {
		return ErrMessageKey
	}
	if l.Record.Digest() != l.Digest {
		return ErrMessagePayload
	}
	return nil
}

type MessageRelayQueue interface {
	LeaseMessageRelay(context.Context) (*MessageLease, error)
	CompleteMessageRelay(context.Context, MessageLease) (bool, error)
	RetryMessageRelay(context.Context, MessageLease) (bool, error)
	BlockMessageRelay(context.Context, MessageLease, string) (bool, error)
}

type MessagePublisher interface {
	Publish(context.Context, string, Record) error
}
