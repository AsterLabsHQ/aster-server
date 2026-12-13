package eventbus

import (
	"context"
	"time"
)

// PublishTimeout must be shorter than the queue lease. The relay will retry
// with the same event identity if the publish outcome is uncertain.
const PublishTimeout = 8 * time.Second

type Lease struct {
	Event       Event
	Token       string
	Attempt     int
	TraceParent string
	TraceState  string
}

type RelayQueue interface {
	LeaseEventRelay(context.Context) (*Lease, error)
	CompleteEventRelay(context.Context, Lease) (bool, error)
	RetryEventRelay(context.Context, Lease) (bool, error)
	BlockEventRelay(context.Context, Lease) (bool, error)
}

type Publisher interface {
	Publish(context.Context, Event) error
}
