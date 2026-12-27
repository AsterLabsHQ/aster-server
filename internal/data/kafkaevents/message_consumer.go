package kafkaevents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

const (
	storeTimeout  = 10 * time.Second
	commitTimeout = 8 * time.Second
)

type MessageProjector interface {
	Position(context.Context, eventbusbiz.MessagePartition) (eventbusbiz.MessagePosition, error)
	Process(context.Context, eventbusbiz.ReceivedMessage, bool) (paused bool, err error)
}

type messageClient interface {
	kmsg.Requestor
	PollRecords(context.Context, int) kgo.Fetches
	AllowRebalance()
	CommitRecords(context.Context, ...*kgo.Record) error
	PauseFetchPartitions(map[string][]int32) map[string][]int32
	ResumeFetchPartitions(map[string][]int32)
	SetOffsets(map[string]map[int32]kgo.EpochOffset)
}

type partitionMode int

const (
	stopped   partitionMode = iota + 1 // needs reconciliation and a new assignment
	unlocated                          // an outage hid its position
	retry
	quarantined
	releaseRequested
	releasing
)

var errMessageSource = errors.New("Kafka message source changed")

type partitionPause struct {
	mode    partitionMode
	offset  int64
	retryAt time.Time
}

type MessageConsumer struct {
	client    messageClient
	name      string
	source    eventbusbiz.BrokerSource
	projector MessageProjector

	// Assignment and operator requests can race the poll loop. Only the
	// polling goroutine seeks, while revocation is blocked.
	mu     sync.Mutex
	pauses map[int32]partitionPause
	delays map[int32]time.Duration
}

// NewMessageConsumer requires a pinned topic instance and group, including
// after a restart. Never infer a new source from an empty offset table.
func NewMessageConsumer(config Config, name string, source eventbusbiz.BrokerSource, projector MessageProjector) (*MessageConsumer, func(), error) {
	if projector == nil {
		return nil, nil, errors.New("message consumer requires a projector")
	}
	if err := (eventbusbiz.MessagePartition{Consumer: name, Source: source}).Validate(); err != nil {
		return nil, nil, err
	}
	c := &MessageConsumer{name: name, source: source, projector: projector, pauses: make(map[int32]partitionPause), delays: make(map[int32]time.Duration)}
	options := append(config.clientOptions("ones-message-consumer"), kgo.ConsumerGroup(source.GroupID),
		kgo.ConsumeStartOffset(kgo.NewOffset().AtStart()), kgo.ConsumeResetOffset(kgo.NoResetOffset()),
		kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll(), kgo.AdjustFetchOffsetsFn(c.assign),
		kgo.OnPartitionsRevoked(c.revoke), kgo.OnPartitionsLost(c.revoke),
		kgo.FetchMaxWait(time.Second), kgo.FetchMaxBytes(1<<20))
	client, err := kgo.NewClient(options...)
	if err != nil {
		return nil, nil, fmt.Errorf("configure Kafka message consumer: %w", err)
	}
	c.client = client
	client.AddConsumeTopics(source.Topic)
	return c, client.CloseAllowingRebalance, nil
}

func (c *MessageConsumer) partition(id int32) eventbusbiz.MessagePartition {
	return eventbusbiz.MessagePartition{Consumer: c.name, Source: c.source, Partition: id}
}

func (c *MessageConsumer) revoke(_ context.Context, _ *kgo.Client, lost map[string][]int32) {
	for _, id := range lost[c.source.Topic] {
		c.forget(id)
	}
}

func (c *MessageConsumer) assign(ctx context.Context, offsets map[string]map[int32]kgo.Offset) (map[string]map[int32]kgo.Offset, error) {
	sourceErr := c.checkSource(ctx)
	for id, offset := range offsets[c.source.Topic] {
		next, ready := c.locate(ctx, id, offset.EpochOffset().Offset, sourceErr)
		offsets[c.source.Topic][id] = kgo.NewOffset().At(next)
		if ready {
			c.forget(id)
			c.client.ResumeFetchPartitions(map[string][]int32{c.source.Topic: {id}})
		}
	}
	return offsets, nil
}

func (c *MessageConsumer) checkSource(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	source, err := readConsumerSource(ctx, c.client, c.source.Topic, c.source.GroupID)
	if err == nil && source != c.source {
		return errMessageSource
	}
	return err
}

// locate finds where a partition continues, or pauses it. After an outage the
// poll loop tries again. The other causes need reconciliation or a release.
func (c *MessageConsumer) locate(ctx context.Context, id int32, committed int64, err error) (next int64, ready bool) {
	var position eventbusbiz.MessagePosition
	if err == nil {
		position, err = c.position(ctx, id, committed)
	}
	state, stage := partitionPause{mode: stopped, offset: position.NextOffset}, "source"
	switch {
	case err == nil && !position.Paused:
		return position.NextOffset, true
	case err == nil:
		state.mode, stage, err = quarantined, "restore", eventbusbiz.ErrMessagePaused
	case errors.Is(err, errMessageSource):
	case errors.Is(err, eventbusbiz.ErrBrokerOffsetAhead):
		stage = "broker_ahead"
	case errors.Is(err, eventbusbiz.ErrMessageOffset):
		stage = "before_log_start"
	default:
		state, stage = partitionPause{mode: unlocated, offset: committed, retryAt: c.backoff(id)}, "assignment"
	}
	c.pause(ctx, id, state, stage, err)
	return position.NextOffset, false
}

// relocate repeats the checks of the assignment after an outage. Revocation is
// blocked, so the partitions still belong to this consumer.
func (c *MessageConsumer) relocate(ctx context.Context, now time.Time) {
	due := make(map[int32]int64)
	c.mu.Lock()
	for id, p := range c.pauses {
		if p.mode == unlocated && !now.Before(p.retryAt) {
			due[id] = p.offset
		}
	}
	c.mu.Unlock()
	if len(due) == 0 {
		return
	}
	sourceErr := c.checkSource(ctx)
	for id, committed := range due {
		if next, ready := c.locate(ctx, id, committed, sourceErr); ready {
			c.forget(id)
			c.seek(id, next)
		}
	}
}

// seek continues at an offset. Records buffered before it are dropped.
func (c *MessageConsumer) seek(id int32, offset int64) {
	c.client.SetOffsets(map[string]map[int32]kgo.EpochOffset{c.source.Topic: {id: {Epoch: -1, Offset: offset}}})
	c.client.ResumeFetchPartitions(map[string][]int32{c.source.Topic: {id}})
}

func (c *MessageConsumer) forget(id int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pauses, id)
	delete(c.delays, id)
}

// backoff doubles from one second to one minute until the partition advances.
func (c *MessageConsumer) backoff(id int32) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.delays[id] = min(max(2*c.delays[id], time.Second), time.Minute)
	return time.Now().Add(c.delays[id])
}

func (c *MessageConsumer) position(ctx context.Context, id int32, committed int64) (eventbusbiz.MessagePosition, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	position, err := c.projector.Position(ctx, c.partition(id))
	if err != nil {
		return position, err
	}
	if committed > position.NextOffset {
		return position, fmt.Errorf("%w: partition %d committed %d durable %d", eventbusbiz.ErrBrokerOffsetAhead, id, committed, position.NextOffset)
	}
	start, err := partitionStart(ctx, c.client, c.source.Topic, id)
	if err != nil {
		return position, err
	}
	if position.NextOffset < start {
		return position, fmt.Errorf("partition %d durable offset %d before Kafka start %d: %w", id, position.NextOffset, start, eventbusbiz.ErrMessageOffset)
	}
	return position, nil
}

func (c *MessageConsumer) pause(ctx context.Context, id int32, state partitionPause, stage string, err error) {
	c.client.PauseFetchPartitions(map[string][]int32{c.source.Topic: {id}})
	c.mu.Lock()
	c.pauses[id] = state
	c.mu.Unlock()

	if ctx.Err() == nil {
		attrs := []slog.Attr{
			slog.String("event", "message.partition_paused"),
			slog.String("stage", stage),
			slog.String("topic", c.source.Topic),
			slog.Int("partition", int(id)),
			slog.Int64("offset", state.offset),
			slog.String("error_type", fmt.Sprintf("%T", err)),
		}
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			attrs = append(attrs, slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
		}
		slog.LogAttrs(ctx, slog.LevelError, "message partition paused", attrs...)
	}
}

// RequestRelease schedules one redelivery of the quarantined original. A
// rebalance cancels the request. The next owner restores the database pause.
func (c *MessageConsumer) RequestRelease(id int32, offset int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pauses[id]
	if p.mode != quarantined || p.offset != offset {
		return errors.New("quarantined offset is not held by this consumer")
	}
	p.mode = releaseRequested
	c.pauses[id] = p
	return nil
}

func (c *MessageConsumer) resume(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, p := range c.pauses {
		switch {
		case p.mode == releaseRequested:
			p.mode = releasing
			c.pauses[id] = p
		case p.mode == retry && !now.Before(p.retryAt):
			delete(c.pauses, id)
		default:
			continue
		}
		c.seek(id, p.offset)
	}
}

func (c *MessageConsumer) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		poll, cancel := context.WithTimeout(ctx, time.Second)
		fetches := c.client.PollRecords(poll, 1)
		cancel()
		err := c.consume(ctx, fetches)
		c.client.AllowRebalance()
		if err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}

func (c *MessageConsumer) consume(ctx context.Context, fetches kgo.Fetches) error {
	for _, failure := range fetches.Errors() {
		if errors.Is(failure.Err, context.DeadlineExceeded) {
			continue
		}
		if failure.Topic != c.source.Topic || failure.Partition < 0 {
			return brokerRequestError("fetch Kafka messages", failure.Err)
		}
		c.pause(ctx, failure.Partition, partitionPause{mode: stopped}, "fetch", failure.Err)
	}
	fetches.EachTopic(func(topic kgo.FetchTopic) {
		changed := uuid.UUID(topic.TopicID).String() != c.source.TopicID
		topic.EachRecord(func(record *kgo.Record) {
			if changed || record.Topic != c.source.Topic {
				c.pause(ctx, record.Partition, partitionPause{mode: stopped}, "source", errMessageSource)
				return
			}
			c.process(ctx, record)
		})
	})
	c.relocate(ctx, time.Now())
	// Drop any buffered records before seeking and resuming.
	c.resume(time.Now())
	return nil
}

func (c *MessageConsumer) process(ctx context.Context, record *kgo.Record) {
	id := record.Partition
	c.mu.Lock()
	p, held := c.pauses[id]
	c.mu.Unlock()
	if held && p.mode != releasing {
		return
	}
	if held && p.offset != record.Offset {
		p.mode = quarantined
		c.pause(ctx, id, p, "release", eventbusbiz.ErrMessageOffset)
		return
	}
	received := eventbusbiz.ReceivedMessage{MessagePartition: c.partition(id), Offset: record.Offset, Key: record.Key, Value: record.Value}
	for _, h := range record.Headers {
		received.Headers = append(received.Headers, eventbusbiz.RawHeader{Key: h.Key, Value: h.Value})
	}
	write, cancel := context.WithTimeout(extractRecordTraceContext(ctx, record), storeTimeout)
	paused, err := c.projector.Process(write, received, held)
	cancel()
	state := partitionPause{mode: retry, offset: record.Offset}
	if err != nil || paused {
		switch {
		case paused || held:
			state.mode = quarantined
		case errors.Is(err, eventbusbiz.ErrMessageOffset), errors.Is(err, eventbusbiz.ErrMessageOriginal):
			state.mode = stopped
		default:
			state.retryAt = c.backoff(id)
		}
		c.pause(ctx, id, state, "store", err)
		return
	}
	commit, cancelCommit := context.WithTimeout(ctx, commitTimeout)
	defer cancelCommit()
	if err := c.client.CommitRecords(commit, record); err != nil {
		// Re-read the same offset. The database confirms it without rerunning
		// the handler, even if Kafka never received the previous commit.
		state.retryAt = c.backoff(id)
		c.pause(ctx, id, state, "commit", err)
		return
	}
	c.forget(id)
}
